package http

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

// teiRerank answers like Text Embeddings Inference's /rerank: one score per
// text, best first, scored here by how often "pgvector" appears.
func teiRerank(w http.ResponseWriter, s seen) {
	texts, _ := s.body["texts"].([]any)
	type hit struct {
		Index int     `json:"index"`
		Score float64 `json:"score"`
	}
	out := make([]hit, len(texts))
	for i, t := range texts {
		out[i] = hit{Index: i, Score: float64(strings.Count(t.(string), "pgvector")) / 10}
	}
	for i := 0; i < len(out); i++ { // best first, as TEI answers
		for j := i + 1; j < len(out); j++ {
			if out[j].Score > out[i].Score {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

type rerankReply struct {
	Model   string `json:"model"`
	Results []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
		Document       *struct {
			Text string `json:"text"`
		} `json:"document"`
	} `json:"results"`
}

func TestRerankBatchesScoresAndOrders(t *testing.T) {
	tei := newUpstream(t, teiRerank)
	h := newHarness(t, setup{servers: map[string]*upstream{"local-tei-rerank": tei},
		env: map[string]string{"LLM_TIER_RERANK": "local-tei-rerank/bge-reranker-base"}})

	docs := make([]string, 40) // two batches: 32 + 8
	for i := range docs {
		docs[i] = fmt.Sprintf("doc %d", i)
	}
	docs[3] = "pgvector pgvector pgvector"
	docs[35] = "pgvector pgvector"
	docs[10] = "pgvector"
	reqBody, _ := json.Marshal(map[string]any{"model": "rerank", "query": "what is pgvector", "documents": docs, "top_n": 3})
	resp, body := h.post(t, "/v1/rerank", string(reqBody), map[string]string{"X-Tenant-ID": "t1"})
	if resp.StatusCode != 200 || resp.Header.Get("X-LLM-Model") != "local-tei-rerank/bge-reranker-base" {
		t.Fatalf("rerank %d %s", resp.StatusCode, body)
	}
	var out rerankReply
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 3 || out.Results[0].Index != 3 || out.Results[1].Index != 35 || out.Results[2].Index != 10 || out.Results[0].Document != nil {
		t.Fatalf("results %+v", out.Results)
	}
	calls := tei.calls()
	if len(calls) != 2 || calls[0].path != "/rerank" || len(calls[0].body["texts"].([]any)) != 32 || len(calls[1].body["texts"].([]any)) != 8 ||
		calls[0].body["truncate"] != true || calls[0].body["query"] != "what is pgvector" {
		t.Fatalf("tei calls %+v", calls)
	}
	rows := h.usage.all()
	if len(rows) != 1 || rows[0].Operation != domain.OpRerank || rows[0].Alias != "rerank" || rows[0].InputTokens <= 0 || rows[0].CostUSD != 0 || rows[0].TenantID != "t1" {
		t.Fatalf("usage %+v", rows)
	}
}

func TestRerankAcceptsObjectsAndReturnsDocuments(t *testing.T) {
	tei := newUpstream(t, teiRerank)
	h := newHarness(t, setup{servers: map[string]*upstream{"local-tei": tei}, env: map[string]string{"LLM_TIER_RERANK": "local-tei/r"}})
	resp, body := h.post(t, "/v1/rerank", `{"query":"q","documents":[{"text":"a"},{"text":"pgvector"}],"return_documents":true}`, nil)
	var out rerankReply
	_ = json.Unmarshal([]byte(body), &out)
	if resp.StatusCode != 200 || len(out.Results) != 2 || out.Results[0].Index != 1 || out.Results[0].Document == nil || out.Results[0].Document.Text != "pgvector" {
		t.Fatalf("rerank %d %s", resp.StatusCode, body)
	}
}

func TestRerankRefusesBadRequestsAndMissingAlias(t *testing.T) {
	tei := newUpstream(t, teiRerank)
	h := newHarness(t, setup{servers: map[string]*upstream{"local-tei": tei},
		env: map[string]string{"LLM_TIER_RERANK": "local-tei/r", "LLM_TIER_EMBED": "local-tei/e"}})
	for _, b := range []string{
		`{"query":"","documents":["a"]}`,
		`{"query":"q","documents":[]}`,
		`{"query":"q","documents":[1]}`,
		`{"query":"q","documents":["a"],"top_n":0}`,
		`{"model":"embed","query":"q","documents":["a"]}`,       // an embed alias
		`{"model":"local-tei/e","query":"q","documents":["a"]}`, // an embed model
		`{"model":"standard","query":"q","documents":["a"]}`,    // a chat alias
	} {
		if resp, body := h.post(t, "/v1/rerank", b, nil); resp.StatusCode != 400 {
			t.Errorf("%s: %d %s", b, resp.StatusCode, body)
		}
	}
	if len(tei.calls()) != 0 {
		t.Fatalf("tei called for bad requests")
	}
	// No rerank model configured: a 400 naming the alias, which callers
	// treat as "skip reranking".
	h2 := newHarness(t, setup{env: map[string]string{}})
	resp, body := h2.post(t, "/v1/rerank", `{"query":"q","documents":["a"]}`, nil)
	if resp.StatusCode != 400 || !strings.Contains(body, "alias") {
		t.Fatalf("no alias: %d %s", resp.StatusCode, body)
	}
}

func TestRerankRelaysServerErrorsInOpenAIFormat(t *testing.T) {
	tei := newUpstream(t, func(w http.ResponseWriter, _ seen) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":"batch size 40 > maximum allowed batch size 32","error_type":"Validation"}`)
	})
	h := newHarness(t, setup{servers: map[string]*upstream{"local-tei": tei}, env: map[string]string{"LLM_TIER_RERANK": "local-tei/r"}})
	resp, body := h.post(t, "/v1/rerank", `{"query":"q","documents":["a"]}`, nil)
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if resp.StatusCode != 422 || json.Unmarshal([]byte(body), &e) != nil || !strings.Contains(e.Error.Message, "maximum allowed batch size") {
		t.Fatalf("error %d %s", resp.StatusCode, body)
	}
}

func TestRerankRoutesNeedALocalServer(t *testing.T) {
	_, err := application.RoutesFromEnv(func(k string) string {
		return map[string]string{"LLM_TIER_RERANK": "openai/rerank-1"}[k]
	})
	if err == nil || !strings.Contains(err.Error(), "local") {
		t.Fatalf("want a local-only error, got %v", err)
	}
}
