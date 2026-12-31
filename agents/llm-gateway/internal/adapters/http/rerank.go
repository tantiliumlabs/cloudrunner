package http

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// Rerank limits. Text Embeddings Inference takes at most 32 texts per call by
// default (--max-client-batch-size), so longer lists go in batches.
const (
	maxRerankDocuments = 1000
	rerankBatch        = 32
	// rerankPairTokens caps the tokens one query-document pair counts for:
	// the server truncates each pair to the model's window (512 for the
	// BERT-family rerankers).
	rerankPairTokens = 512
)

// fmtNative marks an error body in a server's own format, which is never
// relayed as it is.
const fmtNative format = -1

// rerankRequest is the rerank format Cohere, Jina and Voyage share: a query,
// documents as strings or {"text": ...} objects, and how many results to
// return.
type rerankRequest struct {
	Model           string            `json:"model"`
	Query           string            `json:"query"`
	Documents       []json.RawMessage `json:"documents"`
	TopN            *int              `json:"top_n"`
	ReturnDocuments bool              `json:"return_documents"`
}

type rerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
	Document       *struct {
		Text string `json:"text"`
	} `json:"document,omitempty"`
}

// parseRerank checks a rerank request and returns its documents' text.
func parseRerank(body []byte) (rerankRequest, []string, error) {
	var in rerankRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return in, nil, fmt.Errorf("request body is not valid JSON: %v", err)
	}
	if strings.TrimSpace(in.Query) == "" {
		return in, nil, fmt.Errorf("query is required")
	}
	if len(in.Documents) == 0 || len(in.Documents) > maxRerankDocuments {
		return in, nil, fmt.Errorf("documents must list 1 to %d documents", maxRerankDocuments)
	}
	if in.TopN != nil && *in.TopN < 1 {
		return in, nil, fmt.Errorf("top_n must be at least 1")
	}
	docs := make([]string, len(in.Documents))
	for i, raw := range in.Documents {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			docs[i] = s
			continue
		}
		var obj struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(raw, &obj) != nil || obj.Text == nil {
			return in, nil, fmt.Errorf("documents[%d] must be a string or an object with text", i)
		}
		docs[i] = *obj.Text
	}
	return in, docs, nil
}

// rerankTokens estimates the tokens a rerank reads: each document with the
// query, capped at the model's window.
func rerankTokens(query string, docs []string) int64 {
	var n int64
	q := int64(len(query)+3) / 4
	for _, d := range docs {
		n += min(q+int64(len(d)+3)/4, rerankPairTokens)
	}
	return n
}

// rerank serves POST /v1/rerank from the rerank alias: a cross-encoder on
// Text Embeddings Inference scores each document against the query. The
// answer lists results by relevance, best first, each with its index in the
// request.
func (h *handler) rerank(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r, fmtOpenAI)
	if !ok {
		return
	}
	in, docs, err := parseRerank(body)
	if err != nil {
		badRequest(w, fmtOpenAI, err.Error())
		return
	}
	tokens := rerankTokens(in.Query, docs)
	call := callFrom(r, domain.OpRerank, in.Model)
	h.serve(w, r, fmtOpenAI, call, body, tokens, func(ctx context.Context, ref, key string, cw *commitWriter) (result, error) {
		provider, _ := llm.SplitRef(ref)
		scores := make([]float64, len(docs))
		for start := 0; start < len(docs); start += rerankBatch {
			end := min(start+rerankBatch, len(docs))
			if err := h.teiRerank(ctx, provider, key, in.Query, docs[start:end], scores[start:end]); err != nil {
				return result{}, err
			}
		}
		results := make([]rerankResult, len(docs))
		for i, s := range scores {
			results[i] = rerankResult{Index: i, RelevanceScore: s}
			if in.ReturnDocuments {
				results[i].Document = &struct {
					Text string `json:"text"`
				}{Text: docs[i]}
			}
		}
		sort.SliceStable(results, func(a, b int) bool { return results[a].RelevanceScore > results[b].RelevanceScore })
		if in.TopN != nil && *in.TopN < len(results) {
			results = results[:*in.TopN]
		}
		out, err := json.Marshal(struct {
			Model   string         `json:"model"`
			Results []rerankResult `json:"results"`
		}{Model: ref, Results: results})
		if err != nil {
			return result{}, err
		}
		cw.commit(http.StatusOK, "application/json", ref)
		return result{usage: llm.Usage{InputTokens: tokens}}, cw.write(out)
	})
}

// teiRerank scores one batch with Text Embeddings Inference's /rerank and
// writes the scores into out, in the batch's order.
func (h *handler) teiRerank(ctx context.Context, provider, key, query string, texts []string, out []float64) error {
	req, err := json.Marshal(map[string]any{"query": query, "texts": texts, "truncate": true, "raw_scores": false})
	if err != nil {
		return err
	}
	resp, err := h.d.Upstream.PostRoot(ctx, provider, "/rerank", key, nil, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		e := newUpstreamError(provider, fmtNative, resp)
		var v struct {
			Error string `json:"error"`
		}
		if e.msg == "" && json.Unmarshal(e.body, &v) == nil {
			e.msg = v.Error
		}
		return e
	}
	var got []struct {
		Index int     `json:"index"`
		Score float64 `json:"score"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&got); err != nil {
		return fmt.Errorf("%s: rerank answer: %w", provider, err)
	}
	seen := make([]bool, len(texts))
	for _, g := range got {
		if g.Index < 0 || g.Index >= len(texts) || seen[g.Index] {
			return fmt.Errorf("%s: rerank answer has a bad index %d", provider, g.Index)
		}
		seen[g.Index] = true
		out[g.Index] = g.Score
	}
	for i, ok := range seen {
		if !ok {
			return fmt.Errorf("%s: rerank answer has no score for text %d", provider, i)
		}
	}
	return nil
}
