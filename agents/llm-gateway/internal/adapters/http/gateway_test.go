package http

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/provider"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/ratelimit"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

// --- fakes ---

type memUsage struct {
	mu    sync.Mutex
	rows  []*domain.Usage
	spend map[string]float64
}

func (m *memUsage) RecordUsage(_ context.Context, u *domain.Usage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, u)
	return nil
}

func (m *memUsage) RunUsage(_ context.Context, runID string) (int64, float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var tokens int64
	var usd float64
	for _, r := range m.rows {
		if r.RunID == runID {
			tokens += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
			usd += r.CostUSD
		}
	}
	return tokens, usd, nil
}

func (m *memUsage) SpendSince(_ context.Context, tenant string, _ time.Time) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spend[tenant], nil
}

func (m *memUsage) all() []*domain.Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*domain.Usage(nil), m.rows...)
}

type allowAll struct{}

func (allowAll) Authenticate(_ context.Context, tok string) (string, error) {
	if tok != "good-token" {
		return "", errors.New("bad token")
	}
	return "kubeopera-core/agent-runtime", nil
}

// upstream is a fake provider: each request is recorded and answered by fn.
type upstream struct {
	t    *testing.T
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []seen
	fn   func(w http.ResponseWriter, s seen)
}

type seen struct {
	path   string
	header http.Header
	body   map[string]any
}

func newUpstream(t *testing.T, fn func(w http.ResponseWriter, s seen)) *upstream {
	u := &upstream{t: t, fn: fn}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s := seen{path: r.URL.Path, header: r.Header.Clone()}
		_ = json.Unmarshal(raw, &s.body)
		u.mu.Lock()
		u.reqs = append(u.reqs, s)
		u.mu.Unlock()
		u.fn(w, s)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) calls() []seen {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seen(nil), u.reqs...)
}

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, e := range events {
		_, _ = io.WriteString(w, e+"\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func aEvent(typ, data string) string { return "event: " + typ + "\ndata: " + data }

// claudeStream is a complete Messages stream answering text.
func claudeStream(model, text string) []string {
	return []string{
		aEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"`+model+`","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":5,"cache_creation_input_tokens":0}}}`),
		aEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		aEvent("ping", `{"type":"ping"}`),
		aEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`),
		aEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
		aEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":7}}`),
		aEvent("message_stop", `{"type":"message_stop"}`),
	}
}

type setup struct {
	env       map[string]string
	anthropic *upstream
	local     *upstream
	servers   map[string]*upstream // more local servers by provider ("local-<name>")
	keys      map[string]string    // more provider keys
	spend     map[string]float64
	limits    float64 // tenant cap
	rates     string
}

type harness struct {
	srv   *httptest.Server
	usage *memUsage
	gw    *application.Gateway
}

func newHarness(t *testing.T, s setup) *harness {
	t.Helper()
	env := s.env
	routes, err := application.RoutesFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	usage := &memUsage{spend: s.spend}
	rates, err := application.ParseRates(s.rates)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{"anthropic": "sk-platform", "local": "local-key"}
	for p, k := range s.keys {
		keys[p] = k
	}
	gw := &application.Gateway{
		Routes:   routes,
		Keys:     application.NewKeys(nil, keys),
		Budget:   application.NewBudget(usage, application.NewLimits(nil, s.limits, 0), nil),
		Rates:    rates,
		Limiter:  ratelimit.NewMemory(),
		Breakers: application.NewBreakers(5, time.Minute, nil),
		Prices:   application.DefaultPrices,
		Usage:    usage,
	}
	cfg := provider.Config{Retries: -1}
	if s.anthropic != nil {
		cfg.AnthropicBaseURL = s.anthropic.srv.URL
	}
	cfg.Local = map[string]string{}
	if s.local != nil {
		cfg.Local["local"] = s.local.srv.URL + "/v1"
	}
	for p, u := range s.servers {
		cfg.Local[p] = u.srv.URL + "/v1/"
	}
	srv := httptest.NewServer(Router(Deps{Gateway: gw, Upstream: provider.New(cfg, nil), Auth: allowAll{}}))
	t.Cleanup(srv.Close)
	return &harness{srv: srv, usage: usage, gw: gw}
}

func (h *harness) post(t *testing.T, path, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer good-token")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

const streamReq = `{"model":"standard","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

// --- tests ---

func TestMessagesPassThroughToAnthropic(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) { sse(w, claudeStream("claude-sonnet-5-5", "Hello")...) })
	h := newHarness(t, setup{anthropic: a})
	resp, body := h.post(t, "/v1/messages", streamReq, map[string]string{
		"X-Tenant-ID": "t1", "X-Agent-ID": "sre-orchestrator", "X-Run-ID": "r1", "anthropic-beta": "context-1m-2026-01-01",
	})
	if resp.StatusCode != 200 || resp.Header.Get("X-LLM-Model") != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("status %d model %q: %s", resp.StatusCode, resp.Header.Get("X-LLM-Model"), body)
	}
	if strings.Join(claudeStream("claude-sonnet-5-5", "Hello"), "\n\n")+"\n\n" != body {
		t.Fatalf("stream not relayed byte for byte:\n%s", body)
	}
	c := a.calls()[0]
	if c.body["model"] != "claude-sonnet-5-5" || c.header.Get("x-api-key") != "sk-platform" ||
		c.header.Get("anthropic-beta") != "context-1m-2026-01-01" || c.header.Get("anthropic-version") != "2023-06-01" || c.path != "/v1/messages" {
		t.Fatalf("upstream request: %s %v %v", c.path, c.body["model"], c.header)
	}
	if c.header.Get("Authorization") != "" {
		t.Fatal("caller's token forwarded to the provider")
	}
	rows := h.usage.all()
	if len(rows) != 1 {
		t.Fatalf("rows %d", len(rows))
	}
	r := rows[0]
	if r.TenantID != "t1" || r.AgentID != "sre-orchestrator" || r.RunID != "r1" || r.Kind != domain.UsageRun ||
		r.InputTokens != 10 || r.CacheReadTokens != 5 || r.OutputTokens != 7 || r.Alias != "standard" ||
		r.Caller != "kubeopera-core/agent-runtime" || r.Status != "ok" || r.CostUSD <= 0 || r.KeySource != domain.KeyPlatform {
		t.Fatalf("usage row %+v", r)
	}
}

func TestMessagesFallBackBeforeFirstToken(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) {
		switch s.body["model"] {
		case "claude-a": // overloaded, said in the stream before any output
			sse(w, claudeStream("claude-a", "")[0], aEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
		case "claude-b":
			w.WriteHeader(529)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
		default:
			sse(w, claudeStream("claude-c", "from c")...)
		}
	})
	h := newHarness(t, setup{anthropic: a, env: map[string]string{"LLM_TIER_STANDARD": "anthropic/claude-a,anthropic/claude-b,anthropic/claude-c"}})
	resp, body := h.post(t, "/v1/messages", streamReq, nil)
	if resp.StatusCode != 200 || resp.Header.Get("X-LLM-Model") != "anthropic/claude-c" || !strings.Contains(body, "from c") || strings.Contains(body, "Overloaded") {
		t.Fatalf("status %d model %q: %s", resp.StatusCode, resp.Header.Get("X-LLM-Model"), body)
	}
	if n := len(a.calls()); n != 3 {
		t.Fatalf("upstream calls %d", n)
	}
	rows := h.usage.all()
	if len(rows) != 2 || rows[0].Model != "anthropic/claude-a" || rows[0].Status != "error" || rows[1].Model != "anthropic/claude-c" {
		t.Fatalf("rows: %d %+v", len(rows), rows) // claude-b billed nothing, so no row
	}
}

func TestMessagesNoFallBackAfterOutput(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) {
		ev := claudeStream("claude-a", "partial")
		sse(w, append(ev[:4:4], aEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))...)
	})
	h := newHarness(t, setup{anthropic: a, env: map[string]string{"LLM_TIER_STANDARD": "anthropic/claude-a,anthropic/claude-b"}})
	resp, body := h.post(t, "/v1/messages", streamReq, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "partial") || !strings.Contains(body, "overloaded_error") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if n := len(a.calls()); n != 1 {
		t.Fatalf("fell back after output reached the caller (%d calls)", n)
	}
	if rows := h.usage.all(); len(rows) != 1 || rows[0].Status != "error" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestMessagesNonRetryableErrorIsRelayed(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: too large"}}`)
	})
	h := newHarness(t, setup{anthropic: a, env: map[string]string{"LLM_TIER_STANDARD": "anthropic/claude-a,anthropic/claude-b"}})
	resp, body := h.post(t, "/v1/messages", streamReq, nil)
	if resp.StatusCode != 400 || !strings.Contains(body, "max_tokens: too large") || len(a.calls()) != 1 {
		t.Fatalf("status %d calls %d: %s", resp.StatusCode, len(a.calls()), body)
	}
}

func TestBreakerSkipsFailingProvider(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) { w.WriteHeader(500) })
	l := newUpstream(t, func(w http.ResponseWriter, s seen) {
		sse(w, `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"local answer"},"finish_reason":null}]}`,
			`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
			`data: [DONE]`)
	})
	h := newHarness(t, setup{anthropic: a, local: l, env: map[string]string{"LLM_TIER_STANDARD": "anthropic/claude-a,local/qwen"}})
	for i := 0; i < 6; i++ {
		resp, body := h.post(t, "/v1/messages", `{"model":"standard","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "local answer") || !strings.Contains(body, `"type":"message"`) {
			t.Fatalf("call %d: status %d %s", i, resp.StatusCode, body)
		}
	}
	// Five failures open the breaker; the sixth call goes straight to local.
	if n := len(a.calls()); n != 5 {
		t.Fatalf("anthropic called %d times", n)
	}
}

// The primary provider refuses the account (no credit, a revoked key, a
// retired model): the call falls back to the next model, and the breaker
// stays closed because the provider itself is healthy.
func TestFallBackOnAccountErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"no credit", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`},
		{"billing", 402, `{"type":"error","error":{"type":"billing_error","message":"Payment required"}}`},
		{"revoked key", 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`},
		{"retired model", 404, `{"type":"error","error":{"type":"not_found_error","message":"model: claude-a"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newUpstream(t, func(w http.ResponseWriter, s seen) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			l := newUpstream(t, func(w http.ResponseWriter, s seen) {
				sse(w, `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"local answer"},"finish_reason":null}]}`,
					`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
					`data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
					`data: [DONE]`)
			})
			h := newHarness(t, setup{anthropic: a, local: l, env: map[string]string{"LLM_TIER_STANDARD": "anthropic/claude-a,local/qwen"}})
			for i := 0; i < 6; i++ {
				resp, body := h.post(t, "/v1/messages", `{"model":"standard","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`, nil)
				if resp.StatusCode != 200 || resp.Header.Get("X-LLM-Model") != "local/qwen" || !strings.Contains(body, "local answer") {
					t.Fatalf("call %d: status %d model %q: %s", i, resp.StatusCode, resp.Header.Get("X-LLM-Model"), body)
				}
			}
			if n := len(a.calls()); n != 6 {
				t.Fatalf("anthropic called %d times; an account error must not open the breaker", n)
			}
		})
	}
}

func TestChatPassThroughToLocal(t *testing.T) {
	l := newUpstream(t, func(w http.ResponseWriter, s seen) {
		sse(w, `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
			`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hey"},"finish_reason":null}]}`,
			`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":30,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":10}}}`,
			`data: [DONE]`)
	})
	h := newHarness(t, setup{local: l, env: map[string]string{"LLM_TIER_FAST": "local/qwen"}})
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"fast","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "hey") || !strings.Contains(body, "[DONE]") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "prompt_tokens") {
		t.Fatal("usage chunk passed on to a caller that did not ask for it")
	}
	c := l.calls()[0]
	so, _ := c.body["stream_options"].(map[string]any)
	if c.path != "/v1/chat/completions" || c.body["model"] != "qwen" || so["include_usage"] != true || c.header.Get("Authorization") != "Bearer local-key" {
		t.Fatalf("upstream request %s %v %v", c.path, c.body, c.header)
	}
	r := h.usage.all()[0]
	if r.InputTokens != 20 || r.CacheReadTokens != 10 || r.OutputTokens != 4 || r.Alias != "fast" || r.Kind != domain.UsageService {
		t.Fatalf("usage %+v", r)
	}
}

func TestChatTranslatedToClaude(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) {
		msgs, _ := s.body["messages"].([]any)
		if s.body["system"] == nil || len(msgs) != 3 {
			t.Errorf("translated request: %v", s.body)
		}
		sse(w, claudeStream("claude-sonnet-5-5", "translated")...)
	})
	h := newHarness(t, setup{anthropic: a})
	req := `{"model":"standard","messages":[
		{"role":"system","content":"be brief"},
		{"role":"user","content":"what pods?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"list_pods","arguments":"{\"ns\":\"a\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"pod-1"}],
		"tools":[{"type":"function","function":{"name":"list_pods","description":"List pods","parameters":{"type":"object","properties":{"ns":{"type":"string"}}}}}]}`
	resp, body := h.post(t, "/v1/chat/completions", req, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var out struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "chat.completion" || out.Choices[0].Message.Content != "translated" || out.Choices[0].FinishReason != "stop" ||
		out.Usage.PromptTokens != 15 || out.Usage.CompletionTokens != 7 {
		t.Fatalf("response %+v", out)
	}
	// SDK v2 sends the key as a bearer token.
	if hd := a.calls()[0].header; hd.Get("Authorization") != "Bearer sk-platform" && hd.Get("x-api-key") != "sk-platform" {
		t.Fatal("key not sent")
	}
}

func TestMessagesTranslatedToLocalWithToolCall(t *testing.T) {
	l := newUpstream(t, func(w http.ResponseWriter, s seen) {
		sse(w, `data: {"id":"c","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_9","type":"function","function":{"name":"list_pods","arguments":""}}]},"finish_reason":null}]}`,
			`data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"ns\":\"b\"}"}}]},"finish_reason":null}]}`,
			`data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`data: {"id":"c","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":6}}`,
			`data: [DONE]`)
	})
	h := newHarness(t, setup{local: l, env: map[string]string{"LLM_TIER_STANDARD": "local/qwen"}})
	req := `{"model":"standard","max_tokens":100,"stream":true,"system":[{"type":"text","text":"sys"}],
		"messages":[{"role":"user","content":[{"type":"text","text":"pods?"}]}],
		"tools":[{"name":"list_pods","description":"List","input_schema":{"type":"object","properties":{"ns":{"type":"string"}}}}]}`
	resp, body := h.post(t, "/v1/messages", req, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	// Re-read the stream as an Anthropic client would.
	br := bufio.NewReader(strings.NewReader(body))
	var kinds []string
	var toolJSON, stop string
	for {
		ev, err := readEvent(br)
		if err != nil {
			break
		}
		kinds = append(kinds, ev.event)
		var d struct {
			Delta struct {
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
		}
		_ = json.Unmarshal(ev.data, &d)
		toolJSON += d.Delta.PartialJSON
		if d.Delta.StopReason != "" {
			stop = d.Delta.StopReason
		}
	}
	want := "message_start,content_block_start,content_block_delta,content_block_stop,message_delta,message_stop"
	if strings.Join(kinds, ",") != want || toolJSON != `{"ns":"b"}` || stop != "tool_use" {
		t.Fatalf("events %v json %q stop %q\n%s", kinds, toolJSON, stop, body)
	}
	c := l.calls()[0]
	if c.body["model"] != "qwen" {
		t.Fatalf("upstream body %v", c.body)
	}
	if r := h.usage.all()[0]; r.InputTokens != 12 || r.OutputTokens != 6 || r.Model != "local/qwen" {
		t.Fatalf("usage %+v", r)
	}
}

func TestImageSkipsTextOnlyTranslation(t *testing.T) {
	l := newUpstream(t, func(w http.ResponseWriter, s seen) { t.Error("local model called with an image") })
	h := newHarness(t, setup{local: l, env: map[string]string{"LLM_TIER_STANDARD": "local/qwen"}})
	req := `{"model":"standard","max_tokens":10,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`
	resp, body := h.post(t, "/v1/messages", req, nil)
	if resp.StatusCode != 400 || !strings.Contains(body, "image content") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

func TestRefusals(t *testing.T) {
	a := newUpstream(t, func(w http.ResponseWriter, s seen) { sse(w, claudeStream("m", "x")...) })
	h := newHarness(t, setup{anthropic: a, spend: map[string]float64{"broke": 25}, limits: 20, rates: `{"*": 50}`})

	resp, body := h.post(t, "/v1/messages", streamReq, map[string]string{"X-Tenant-ID": "broke"})
	if resp.StatusCode != 402 || !strings.Contains(body, "budget_exceeded") {
		t.Fatalf("over budget: %d %s", resp.StatusCode, body)
	}
	// The first call fits a full bucket and leaves it in debt; the next waits.
	if resp, body := h.post(t, "/v1/messages", streamReq, map[string]string{"X-Tenant-ID": "busy"}); resp.StatusCode != 200 {
		t.Fatalf("first call: %d %s", resp.StatusCode, body)
	}
	resp, body = h.post(t, "/v1/messages", streamReq, map[string]string{"X-Tenant-ID": "busy"})
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, "rate_limit_error") {
		t.Fatalf("rate limited: %d %s", resp.StatusCode, body)
	}
	resp, body = h.post(t, "/v1/chat/completions", `{"model":"gpt-9","messages":[]}`, nil)
	if resp.StatusCode != 400 || !strings.Contains(body, `"error"`) {
		t.Fatalf("unknown model: %d %s", resp.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/messages", strings.NewReader(streamReq))
	req.Header.Set("x-api-key", "stolen")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.StatusCode != 401 {
		t.Fatalf("bad token: %d", r.StatusCode)
	}
	if n := len(a.calls()); n != 1 {
		t.Fatalf("provider called %d times; only the first busy call should reach it", n)
	}
}

func TestEmbeddingsAndModels(t *testing.T) {
	l := newUpstream(t, func(w http.ResponseWriter, s seen) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"bge-m3","usage":{"prompt_tokens":4,"total_tokens":4}}`)
	})
	h := newHarness(t, setup{local: l, env: map[string]string{"LLM_TIER_EMBED": "local/bge-m3"}})
	resp, body := h.post(t, "/v1/embeddings", `{"model":"embed","input":["kube"]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "embedding") || l.calls()[0].path != "/v1/embeddings" || l.calls()[0].body["model"] != "bge-m3" {
		t.Fatalf("embeddings %d %s", resp.StatusCode, body)
	}
	if r := h.usage.all()[0]; r.InputTokens != 4 || r.Operation != domain.OpEmbeddings || r.Alias != "embed" {
		t.Fatalf("usage %+v", r)
	}
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer good-token")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	var list struct {
		Data []struct {
			ID     string   `json:"id"`
			Models []string `json:"models"`
		} `json:"data"`
	}
	_ = json.NewDecoder(r.Body).Decode(&list)
	if len(list.Data) != 4 || list.Data[0].ID != "fast" || list.Data[3].Models[0] != "local/bge-m3" {
		t.Fatalf("models %+v", list)
	}
}

// Each local server gets its own base URL and key, in both formats.
func TestLocalServersEachWithOwnURLAndKey(t *testing.T) {
	chat := newUpstream(t, func(w http.ResponseWriter, s seen) {
		if s.body["stream"] == true { // the translated path streams
			sse(w, `data: {"id":"c","choices":[{"index":0,"delta":{"role":"assistant","content":"from vllm"},"finish_reason":null}]}`,
				`data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`data: {"id":"c","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
				`data: [DONE]`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","model":"qwen","choices":[{"index":0,"message":{"role":"assistant","content":"from vllm"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	})
	embed := newUpstream(t, func(w http.ResponseWriter, s seen) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"bge-m3","usage":{"prompt_tokens":3,"total_tokens":3}}`)
	})
	h := newHarness(t, setup{
		servers: map[string]*upstream{"local-vllm": chat, "local-tei": embed},
		keys:    map[string]string{"local-vllm": "vllm-key"},
		env:     map[string]string{"LLM_TIER_STANDARD": "local-vllm/qwen", "LLM_TIER_EMBED": "local-tei/bge-m3"},
	})

	resp, body := h.post(t, "/v1/chat/completions", `{"model":"standard","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "from vllm") {
		t.Fatalf("chat %d %s", resp.StatusCode, body)
	}
	resp, body = h.post(t, "/v1/messages", `{"model":"standard","max_tokens":50,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "from vllm") || !strings.Contains(body, `"type":"message"`) {
		t.Fatalf("messages %d %s", resp.StatusCode, body)
	}
	resp, body = h.post(t, "/v1/embeddings", `{"model":"embed","input":["kube"]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "embedding") {
		t.Fatalf("embeddings %d %s", resp.StatusCode, body)
	}

	if n := len(chat.calls()); n != 2 {
		t.Fatalf("vllm got %d calls, want 2", n)
	}
	for _, c := range chat.calls() {
		if c.path != "/v1/chat/completions" || c.body["model"] != "qwen" || c.header.Get("Authorization") != "Bearer vllm-key" {
			t.Fatalf("vllm request %s %v %v", c.path, c.body, c.header)
		}
	}
	e := embed.calls()
	if len(e) != 1 || e[0].path != "/v1/embeddings" || e[0].body["model"] != "bge-m3" {
		t.Fatalf("tei requests %+v", e)
	}
	if a := e[0].header.Get("Authorization"); a != "" {
		t.Fatalf("tei has no key but got Authorization %q", a)
	}
	rows := h.usage.all()
	if len(rows) != 3 || rows[0].Model != "local-vllm/qwen" || rows[2].Model != "local-tei/bge-m3" || rows[2].CostUSD != 0 || !rows[2].Priced {
		t.Fatalf("usage %+v", rows)
	}
}
