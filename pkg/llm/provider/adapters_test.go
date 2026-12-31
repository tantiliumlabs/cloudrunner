package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		var probe struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(e), &probe)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", probe.Type, e)
	}
}

type recorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	keys   []string
}

func (r *recorder) record(req *http.Request) int {
	raw, _ := io.ReadAll(req.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, m)
	key := req.Header.Get("X-Api-Key")
	if key == "" {
		key = strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	}
	r.keys = append(r.keys, key)
	return len(r.bodies)
}

// A full tool loop against a fake Messages API: thinking and a tool call on
// turn one, then the answer. Checks the request shape, per-call key override,
// streaming, usage and exact replay of the signed thinking block.
func TestAnthropicToolLoop(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch rec.record(r) {
		case 1:
			sse(w,
				`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":100,"output_tokens":1,"cache_read_input_tokens":50,"cache_creation_input_tokens":0}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"check pods"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG123"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"get_pods","input":{}}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"namespace\":"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"web\"}"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":30}}`,
				`{"type":"message_stop"}`,
			)
		default:
			sse(w,
				`{"type":"message_start","message":{"id":"m2","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":200,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"All "}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"healthy."}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}`,
				`{"type":"message_stop"}`,
			)
		}
	}))
	defer srv.Close()

	m := NewAnthropic(AnthropicConfig{Model: "claude-sonnet-5-5", APIKey: "platform-key", BaseURL: srv.URL})
	tool, err := NewTool("get_pods", "List pods", func(_ context.Context, p echoParams) (string, error) {
		return "3 pods in " + p.Namespace, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var text, thinking strings.Builder
	res, err := RunLoop(context.Background(), m, Request{
		System: "You are an SRE.", Messages: []Message{UserText("how is web?")},
		Thinking: true, Cache: true, Effort: EffortMedium, MaxTokens: 8000,
		Keys: map[string]string{"anthropic": "tenant-key"},
	}, []Tool{tool}, LoopConfig{}, func(e Event) {
		if e.Kind == EventText {
			text.WriteString(e.Text)
		} else {
			thinking.WriteString(e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "All healthy." || text.String() != "All healthy." || thinking.String() != "check pods" {
		t.Fatalf("text %q streamed %q thinking %q", res.Text(), text.String(), thinking.String())
	}
	if res.Usage.Total() != 100+50+30+200+12 {
		t.Fatalf("usage %+v", res.Usage)
	}
	if rec.keys[0] != "tenant-key" {
		t.Fatalf("per-call key not used: %q", rec.keys[0])
	}

	first := rec.bodies[0]
	if first["model"] != "claude-sonnet-5-5" || first["max_tokens"] != float64(8000) {
		t.Fatalf("first request %v", first)
	}
	if th := first["thinking"].(map[string]any); th["type"] != "adaptive" || th["display"] != "summarized" {
		t.Fatalf("thinking %v", th)
	}
	if oc := first["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Fatalf("output_config %v", oc)
	}
	if _, ok := first["cache_control"]; !ok {
		t.Fatal("cache_control missing")
	}
	toolDef := first["tools"].([]any)[0].(map[string]any)
	schema := toolDef["input_schema"].(map[string]any)
	if toolDef["name"] != "get_pods" || schema["additionalProperties"] != false || fmt.Sprint(schema["required"]) != "[namespace]" {
		t.Fatalf("tool def %v", toolDef)
	}

	// Turn two must replay the assistant turn exactly, signature included,
	// then the tool result.
	msgs := rec.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request has %d messages", len(msgs))
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if b := asst[0].(map[string]any); b["type"] != "thinking" || b["signature"] != "SIG123" {
		t.Fatalf("thinking block not replayed: %v", b)
	}
	if b := asst[1].(map[string]any); b["type"] != "tool_use" || fmt.Sprint(b["input"]) != "map[namespace:web]" {
		t.Fatalf("tool_use block: %v", b)
	}
	result := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "tu_1" || !strings.Contains(fmt.Sprint(result["content"]), "3 pods in web") {
		t.Fatalf("tool_result: %v", result)
	}
}

func TestAnthropicErrorsAreClassified(t *testing.T) {
	status := 529
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
	}))
	defer srv.Close()
	m := NewAnthropic(AnthropicConfig{Model: "claude-haiku-5-5", APIKey: "k", BaseURL: srv.URL, Options: []option.RequestOption{option.WithMaxRetries(0)}})
	_, err := m.Generate(context.Background(), &Request{Messages: []Message{UserText("hi")}}, nil)
	if !IsRetryable(err) {
		t.Fatalf("529 should be retryable: %v", err)
	}
	status = 400
	_, err = m.Generate(context.Background(), &Request{Messages: []Message{UserText("hi")}}, nil)
	if err == nil || IsRetryable(err) {
		t.Fatalf("400 should not be retryable: %v", err)
	}
}

// Replaying a Claude turn to a different model must fall back to the neutral
// parts rather than send another model's thinking signature.
func TestAnthropicNativeReplayOnlyForSameModel(t *testing.T) {
	m := NewAnthropic(AnthropicConfig{Model: "claude-opus-5-5", APIKey: "k", BaseURL: "http://unused"})
	other := Message{Role: RoleAssistant, Parts: []Part{{Kind: PartText, Text: "hello"}},
		Native: &Native{Provider: "anthropic", Model: "claude-sonnet-5-5", Value: "not a param"}}
	got := m.messages([]Message{UserText("hi"), other})
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"text":"hello"`) {
		t.Fatalf("neutral parts not used: %s", raw)
	}
}

func TestOpenAICompatToolLoop(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		n := rec.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"choices":[{"delta":{"reasoning_content":"think"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"get_pods","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"namespace\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"web\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":9,"prompt_tokens_details":{"cached_tokens":10}}}`,
		}
		if n > 1 {
			chunks = []string{
				`{"choices":[{"delta":{"content":"All "}}]}`,
				`{"choices":[{"delta":{"content":"healthy."},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":60,"completion_tokens":4}}`,
			}
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	m := NewOpenAICompat(OpenAIConfig{Provider: "local", Model: "qwen3-32b", BaseURL: srv.URL + "/v1/"})
	tool, _ := NewTool("get_pods", "List pods", func(_ context.Context, p echoParams) (string, error) {
		return "3 pods in " + p.Namespace, nil
	})
	var thinking strings.Builder
	res, err := RunLoop(context.Background(), m, Request{
		System: "sys", Messages: []Message{UserText("how is web?")}, MaxTokens: 500,
		Keys: map[string]string{"local": "lk", "anthropic": "not-for-local"},
	}, []Tool{tool}, LoopConfig{}, func(e Event) {
		if e.Kind == EventThinking {
			thinking.WriteString(e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "All healthy." || thinking.String() != "think" {
		t.Fatalf("text %q thinking %q", res.Text(), thinking.String())
	}
	if res.Usage != (Usage{InputTokens: 30 + 60, CacheReadTokens: 10, OutputTokens: 13}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	if rec.keys[0] != "lk" {
		t.Fatalf("key %q", rec.keys[0])
	}
	first := rec.bodies[0]
	if first["max_tokens"] != float64(500) || first["model"] != "qwen3-32b" {
		t.Fatalf("first body %v", first)
	}
	fn := first["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "get_pods" || fn["parameters"].(map[string]any)["type"] != "object" {
		t.Fatalf("tool def %v", fn)
	}
	msgs := rec.bodies[1]["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("want system,user,assistant,tool; got %v", msgs)
	}
	asst := msgs[2].(map[string]any)
	call := asst["tool_calls"].([]any)[0].(map[string]any)
	if call["id"] != "call_a" || call["function"].(map[string]any)["arguments"] != `{"namespace":"web"}` {
		t.Fatalf("assistant tool call %v", call)
	}
	if tm := msgs[3].(map[string]any); tm["role"] != "tool" || tm["tool_call_id"] != "call_a" || !strings.Contains(tm["content"].(string), "\n3 pods in web\n") {
		t.Fatalf("tool message %v", tm)
	}
}

func TestOpenAICompatRetriesThenClassifies(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"error":"rate limited"}`, http.StatusTooManyRequests)
	}))
	defer srv.Close()
	m := NewOpenAICompat(OpenAIConfig{Provider: "openai", Model: "gpt-x", BaseURL: srv.URL, MaxRetries: 1})
	_, err := m.Generate(context.Background(), &Request{Messages: []Message{UserText("hi")}}, nil)
	if !IsRetryable(err) || calls != 2 {
		t.Fatalf("err %v calls %d", err, calls)
	}
}

func TestOpenAICompatRejectsInvalidToolArguments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"t","arguments":"{\"a\":"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	m := NewOpenAICompat(OpenAIConfig{Model: "m", BaseURL: srv.URL})
	if _, err := m.Generate(context.Background(), &Request{Messages: []Message{UserText("hi")}}, nil); err == nil {
		t.Fatal("expected an error for truncated tool arguments")
	}
}

func TestAccountError(t *testing.T) {
	for _, tc := range []struct {
		status int
		msg    string
		want   bool
	}{
		{401, "", true},
		{402, "", true},
		{403, "", true},
		{404, "model not found", true},
		{400, "Your credit balance is too low to access the Anthropic API.", true},
		{400, "max_tokens: too large", false},
		{429, "rate limited", false},
		{500, "", false},
	} {
		if got := AccountError(tc.status, tc.msg); got != tc.want {
			t.Errorf("AccountError(%d, %q) = %v, want %v", tc.status, tc.msg, got, tc.want)
		}
	}
}

func TestDocumentsPerProvider(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		sse(w,
			`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`)
	}))
	defer srv.Close()
	req := &Request{Messages: []Message{UserDocument(Document{Title: "Deck", Data: []byte("abc")}, "Read it")}}

	a := NewAnthropic(AnthropicConfig{Model: "claude-opus-5-5", APIKey: "k", BaseURL: srv.URL})
	if _, err := a.Generate(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	blk := rec.bodies[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if blk["type"] != "document" || blk["title"] != "Deck" || blk["source"].(map[string]any)["data"] != "YWJj" {
		t.Fatalf("block %v", blk)
	}

	// A model that cannot read it says so and lets the router move on.
	o := NewOpenAICompat(OpenAIConfig{Provider: "local", Model: "m", BaseURL: srv.URL})
	_, err := o.Generate(context.Background(), req, nil)
	if !errors.Is(err, ErrDocumentUnsupported) || !IsRetryable(err) || len(rec.bodies) != 1 {
		t.Fatalf("err %v, calls %d", err, len(rec.bodies))
	}
}
