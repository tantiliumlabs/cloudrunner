package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type gwSeen struct {
	header http.Header
	body   map[string]any
}

type fakeGateway struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	calls []gwSeen
	reply func(w http.ResponseWriter, n int)
}

func newFakeGateway(t *testing.T, reply func(w http.ResponseWriter, n int)) *fakeGateway {
	f := &fakeGateway{t: t, reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		f.mu.Lock()
		f.calls = append(f.calls, gwSeen{header: r.Header.Clone(), body: b})
		n := len(f.calls)
		f.mu.Unlock()
		f.reply(w, n)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func streamEvents(w http.ResponseWriter, model string, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	if model != "" {
		w.Header().Set("X-LLM-Model", model)
	}
	w.WriteHeader(http.StatusOK)
	for _, e := range events {
		_, _ = io.WriteString(w, "event: x\ndata: "+e+"\n\n")
	}
}

var toolTurn = []string{
	`{"type":"message_start","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":40,"cache_read_input_tokens":10,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"check pods"}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig1"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Looking"}}`,
	`{"type":"content_block_stop","index":1}`,
	`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu_1","name":"list_pods","input":{}}}`,
	`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"ns\":"}}`,
	`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"web\"}"}}`,
	`{"type":"content_block_stop","index":2}`,
	`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":25}}`,
	`{"type":"message_stop"}`,
}

func TestGatewayToolTurnAndReplay(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		if n == 1 {
			streamEvents(w, "anthropic/claude-sonnet-5-5", toolTurn...)
			return
		}
		streamEvents(w, "anthropic/claude-sonnet-5-5",
			`{"type":"message_start","message":{"usage":{"input_tokens":60}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"3 pods"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
			`{"type":"message_stop"}`)
	})
	g := NewGateway(GatewayConfig{URL: f.srv.URL + "/", Token: "sa-token"}).WithLabels(func(context.Context) CallLabels {
		return CallLabels{Agent: "observability", Run: "run-1", Kind: "run"}
	})
	r := NewGatewayRouter(g)
	var events []Event
	req := &Request{
		Tier: TierStandard, Tenant: "t1", System: "sys", Thinking: true, Cache: true, Effort: EffortHigh,
		Messages: []Message{UserText("pods?")},
		Tools:    []ToolSpec{{Name: "list_pods", Description: "List", Schema: json.RawMessage(`{"type":"object","properties":{"ns":{"type":"string"}}}`)}},
		Keys:     map[string]string{"anthropic": "must-not-be-sent"},
	}
	resp, err := r.Generate(context.Background(), req, func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != StopToolUse || resp.Model != "anthropic/claude-sonnet-5-5" || resp.Message.Text() != "Looking" {
		t.Fatalf("response %+v", resp)
	}
	calls := resp.Message.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "tu_1" || string(calls[0].Input) != `{"ns":"web"}` {
		t.Fatalf("tool calls %+v", calls)
	}
	if resp.Usage != (Usage{InputTokens: 40, OutputTokens: 25, CacheReadTokens: 10}) {
		t.Fatalf("usage %+v", resp.Usage)
	}
	if len(events) != 2 || events[0].Kind != EventThinking || events[1].Text != "Looking" {
		t.Fatalf("events %+v", events)
	}

	c := f.calls[0]
	h := c.header
	if h.Get("Authorization") != "Bearer sa-token" || h.Get("X-Tenant-ID") != "t1" || h.Get("X-Agent-ID") != "observability" ||
		h.Get("X-Run-ID") != "run-1" || h.Get("X-Usage-Kind") != "run" || h.Get("x-api-key") != "" {
		t.Fatalf("headers %v", h)
	}
	b := c.body
	if b["model"] != "standard" || b["stream"] != true || b["max_tokens"] != float64(16000) || b["cache_control"] == nil ||
		b["thinking"].(map[string]any)["type"] != "adaptive" || b["output_config"].(map[string]any)["effort"] != "high" {
		t.Fatalf("body %v", b)
	}
	if strings.Contains(mustJSON(t, b), "must-not-be-sent") {
		t.Fatal("a provider key was sent to the gateway")
	}

	// Next turn: the assistant turn is replayed exactly, signature included.
	req.Messages = append(req.Messages, resp.Message, Message{Role: RoleUser, Parts: []Part{{Kind: PartToolResult, ToolResult: &ToolResult{CallID: "tu_1", Content: "a b c"}}}})
	resp, err = r.Generate(context.Background(), req, nil)
	if err != nil || resp.Message.Text() != "3 pods" || resp.Stop != StopEnd {
		t.Fatalf("turn 2: %+v %v", resp, err)
	}
	msgs := f.calls[1].body["messages"].([]any)
	asst := msgs[1].(map[string]any)["content"].([]any)
	if len(asst) != 3 {
		t.Fatalf("replayed %v", asst)
	}
	th := asst[0].(map[string]any)
	if th["type"] != "thinking" || th["thinking"] != "check pods" || th["signature"] != "sig1" {
		t.Fatalf("thinking block %v", th)
	}
	tu := asst[2].(map[string]any)
	if tu["type"] != "tool_use" || tu["input"].(map[string]any)["ns"] != "web" {
		t.Fatalf("tool block %v", tu)
	}
	tr := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != "tu_1" || tr["content"] != "a b c" {
		t.Fatalf("tool result %v", tr)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGatewayPinnedModelName(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		streamEvents(w, "", `{"type":"message_start","message":{"model":"qwen","usage":{"input_tokens":1}}}`, `{"type":"message_stop"}`)
	})
	r := NewGatewayRouter(NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"}))
	if got := r.Candidates(&Request{Model: "local-vllm/qwen"}); len(got) != 1 || got[0] != "local-vllm/qwen" {
		t.Fatalf("candidates %v", got)
	}
	if p := r.Providers(&Request{Tier: TierDeep}); len(p) != 1 || p[0] != "gateway" {
		t.Fatalf("providers %v", p)
	}
	resp, err := r.Generate(context.Background(), &Request{Model: "local-vllm/qwen", Messages: []Message{UserText("hi")}}, nil)
	if err != nil || f.calls[0].body["model"] != "local-vllm/qwen" || resp.Model != "qwen" {
		t.Fatalf("%+v %v %v", resp, err, f.calls[0].body["model"])
	}
	if _, err := r.Generate(context.Background(), &Request{Tier: TierDeep}, nil); err != nil || f.calls[1].body["model"] != "deep" {
		t.Fatalf("deep: %v %v", err, f.calls[1].body["model"])
	}
}

func TestGatewayErrors(t *testing.T) {
	status := http.StatusPaymentRequired
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"budget_exceeded","message":"Monthly AI spending limit reached ($5.00 of $5.00)."}}`)
	})
	g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"})
	_, err := g.Generate(context.Background(), &Request{Tenant: "t1"}, nil)
	if !errors.Is(err, ErrBudgetExceeded) || IsRetryable(err) || !strings.Contains(err.Error(), "$5.00 of $5.00") {
		t.Fatalf("402: %v", err)
	}
	status = http.StatusServiceUnavailable
	_, err = g.Generate(context.Background(), &Request{}, nil)
	if errors.Is(err, ErrBudgetExceeded) || !IsRetryable(err) {
		t.Fatalf("503: %v", err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("an answer from the gateway is not repeated: %d calls", len(f.calls))
	}
}

func TestGatewayMessage(t *testing.T) {
	cases := []struct {
		status int
		typ    string
		user   bool
		retry  bool
	}{
		{402, "budget_exceeded", true, false},
		{403, "permission_error", true, false},
		{429, "quota_exceeded", true, false},
		{429, "rate_limit_error", false, true},
		{400, "invalid_request_error", false, false},
		{503, "overloaded_error", false, true},
	}
	for _, c := range cases {
		f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"`+c.typ+`","message":"Ask your admin."}}`)
		})
		_, err := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"}).Generate(context.Background(), &Request{}, nil)
		msg, user := GatewayMessage(err)
		if user != c.user || (user && msg != "Ask your admin.") || IsRetryable(err) != c.retry {
			t.Errorf("%d %s: message %q %v, retryable %v", c.status, c.typ, msg, user, IsRetryable(err))
		}
	}
	if _, ok := GatewayMessage(errors.New("other")); ok {
		t.Error("a non-gateway error has no gateway message")
	}
}

func TestGatewayStreamError(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		streamEvents(w, "anthropic/claude-a",
			`{"type":"message_start","message":{"usage":{"input_tokens":9}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"par"}}`,
			`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	})
	resp, err := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"}).Generate(context.Background(), &Request{}, nil)
	if err == nil || !strings.Contains(err.Error(), "Overloaded") || resp == nil || resp.Usage.InputTokens != 9 {
		t.Fatalf("%+v %v", resp, err)
	}
	f2 := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		streamEvents(w, "", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`) // cut short
	})
	if _, err := NewGateway(GatewayConfig{URL: f2.srv.URL, Token: "x"}).Generate(context.Background(), &Request{}, nil); err == nil || !IsRetryable(err) {
		t.Fatalf("cut-short stream: %v", err)
	}
}

func TestGatewayRetriesOnlyWhenUnreachable(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		if n == 1 {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway) // a proxy: the gateway pod is gone
			return
		}
		streamEvents(w, "m", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`, `{"type":"message_stop"}`)
	})
	g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"})
	g.sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := g.Generate(context.Background(), &Request{}, nil); err != nil || len(f.calls) != 2 {
		t.Fatalf("%v after %d calls", err, len(f.calls))
	}
	down := NewGateway(GatewayConfig{URL: "http://127.0.0.1:1", Token: "x"})
	down.sleep = g.sleep
	if _, err := down.Generate(context.Background(), &Request{}, nil); err == nil || !IsRetryable(err) {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestGatewayTokenFile(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		streamEvents(w, "m", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`, `{"type":"message_stop"}`)
	})
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("tok-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := GatewayFromEnv(func(k string) string {
		return map[string]string{"LLM_GATEWAY_URL": f.srv.URL, "LLM_GATEWAY_TOKEN_FILE": path, "AI_USAGE_SOURCE": "kubeopera-ai"}[k]
	})
	if _, err := g.Generate(context.Background(), &Request{}, nil); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(path, []byte("tok-2"), 0o600)
	g.tokenAt = time.Now().Add(-2 * time.Minute) // as if a minute passed
	if _, err := g.Generate(context.Background(), &Request{}, nil); err != nil {
		t.Fatal(err)
	}
	if a, b := f.calls[0].header.Get("Authorization"), f.calls[1].header.Get("Authorization"); a != "Bearer tok-1" || b != "Bearer tok-2" {
		t.Fatalf("tokens %q %q", a, b)
	}
	if a := f.calls[0].header.Get("X-Agent-ID"); a != "kubeopera-ai" {
		t.Fatalf("X-Agent-ID %q, want the service's name", a)
	}
	if GatewayFromEnv(func(string) string { return "" }) != nil {
		t.Fatal("no LLM_GATEWAY_URL: want nil")
	}
	missing := NewGateway(GatewayConfig{URL: f.srv.URL, TokenFile: filepath.Join(t.TempDir(), "none")})
	if _, err := missing.Generate(context.Background(), &Request{}, nil); err == nil {
		t.Fatal("no token: want an error")
	}
}

func TestGatewayAliases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer x" {
			t.Errorf("%s %v", r.URL.Path, r.Header)
		}
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"fast","object":"model","models":["anthropic/claude-haiku-5-5"]},{"id":"standard","models":["anthropic/claude-sonnet-5-5","local/qwen"]}]}`)
	}))
	defer srv.Close()
	got, err := NewGateway(GatewayConfig{URL: srv.URL, Token: "x"}).Aliases(context.Background())
	if err != nil || len(got) != 2 || got[1].Name != "standard" || len(got[1].Models) != 2 || got[1].Models[1] != "local/qwen" {
		t.Fatalf("%+v %v", got, err)
	}
}
