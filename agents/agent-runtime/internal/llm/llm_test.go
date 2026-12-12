package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type echoParams struct {
	Namespace string `json:"namespace" jsonschema:"description=Kubernetes namespace,required"`
	Limit     int    `json:"limit,omitempty" jsonschema:"description=Max rows"`
}

func TestSchemaForMatchesToolRunnerShape(t *testing.T) {
	raw, err := SchemaFor[echoParams]()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "object" || got["additionalProperties"] != false {
		t.Fatalf("want closed object schema, got %s", raw)
	}
	if _, ok := got["$schema"]; ok {
		t.Fatalf("$schema should be stripped: %s", raw)
	}
	req, _ := got["required"].([]any)
	if len(req) != 1 || req[0] != "namespace" {
		t.Fatalf("required = %v", got["required"])
	}
	props := got["properties"].(map[string]any)
	ns := props["namespace"].(map[string]any)
	if ns["type"] != "string" || ns["description"] != "Kubernetes namespace" {
		t.Fatalf("namespace prop = %v", ns)
	}
}

func TestSchemaForEmptyStructHasProperties(t *testing.T) {
	raw, err := SchemaFor[struct{}]()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"properties":{}`) {
		t.Fatalf("empty struct schema lacks properties: %s", raw)
	}
}

func TestNewToolDecodesInputAndMarksErrors(t *testing.T) {
	tool, err := NewTool("echo", "echo", func(_ context.Context, p echoParams) (string, error) {
		if p.Namespace == "bad" {
			return "", errors.New("boom")
		}
		return "ns=" + p.Namespace, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := tool.Call(context.Background(), json.RawMessage(`{"namespace":"web"}`)); out.Content != "ns=web" || out.IsError {
		t.Fatalf("got %+v", out)
	}
	if out := tool.Call(context.Background(), json.RawMessage(`{"namespace":"bad"}`)); !out.IsError || out.Content != "error: boom" {
		t.Fatalf("got %+v", out)
	}
	if out := tool.Call(context.Background(), json.RawMessage(`{"namespace":`)); !out.IsError {
		t.Fatalf("invalid JSON should be an error result, got %+v", out)
	}
	if tool.Effect() != EffectReadOnly || WithEffect(tool, EffectWrite).Effect() != EffectWrite {
		t.Fatal("effects")
	}
}

func TestRunLoopRunsToolsInParallelAndKeepsOrder(t *testing.T) {
	var inflight, peak int32
	slow := NewRawTool("slow", "", EmptySchema, func(_ context.Context, in json.RawMessage) (string, error) {
		n := atomic.AddInt32(&inflight, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		atomic.AddInt32(&inflight, -1)
		return string(in), nil
	})
	m := NewScripted(
		Step{Calls: []ToolCall{Call("a", "slow", map[string]int{"n": 1}), Call("b", "slow", map[string]int{"n": 2}), Call("c", "nope", nil)}, Usage: Usage{InputTokens: 10, OutputTokens: 5}},
		Step{Text: "done", Usage: Usage{InputTokens: 20, OutputTokens: 7, CacheReadTokens: 3}},
	)
	var streamed strings.Builder
	res, err := RunLoop(context.Background(), m, Request{Tier: TierStandard, Messages: []Message{UserText("go")}}, []Tool{slow}, LoopConfig{}, func(e Event) { streamed.WriteString(e.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "done" || streamed.String() != "done" || res.Iterations != 2 || res.Stop != StopEnd {
		t.Fatalf("result %+v", res)
	}
	if got := res.Usage.Total(); got != 45 {
		t.Fatalf("usage total %d", got)
	}
	if peak < 2 {
		t.Fatalf("tool calls did not overlap (peak %d)", peak)
	}
	results := m.Requests[1].Messages[2].Parts
	if len(results) != 3 || results[0].ToolResult.CallID != "a" || !strings.Contains(results[1].ToolResult.Content, "\n{\"n\":2}\n") {
		t.Fatalf("results out of order: %+v", results)
	}
	if !results[2].ToolResult.IsError || !strings.Contains(results[2].ToolResult.Content, "unknown tool") {
		t.Fatalf("unknown tool result: %+v", results[2].ToolResult)
	}
	if len(m.Requests[0].Tools) != 1 || m.Requests[0].Tools[0].Name != "slow" {
		t.Fatalf("tools not sent: %+v", m.Requests[0].Tools)
	}
}

func TestRunLoopStopsAtIterationLimitAndKeepsUsage(t *testing.T) {
	loopForever := Step{Respond: func(*Request) Step {
		return Step{Calls: []ToolCall{Call("x", "noop", nil)}, Usage: Usage{OutputTokens: 1}}
	}}
	m := NewScripted(loopForever, loopForever, loopForever)
	noop := NewRawTool("noop", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) { return "ok", nil })
	res, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{noop}, LoopConfig{MaxIterations: 3}, nil)
	if !errors.Is(err, ErrMaxIterations) || res.Usage.OutputTokens != 3 {
		t.Fatalf("err %v usage %+v", err, res.Usage)
	}
}

func TestRunLoopNeverRunsToolsFromTruncatedTurn(t *testing.T) {
	ran := false
	tool := NewRawTool("t", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) { ran = true; return "", nil })
	m := NewScripted(Step{Calls: []ToolCall{Call("1", "t", nil)}, Stop: StopMaxTokens})
	res, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{tool}, LoopConfig{}, nil)
	if err != nil || ran || res.Stop != StopMaxTokens {
		t.Fatalf("err %v ran %v stop %s", err, ran, res.Stop)
	}
}

func TestRunLoopTruncatesLargeOutputAndRecoversPanics(t *testing.T) {
	big := NewRawTool("big", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return strings.Repeat("é", 100), nil
	})
	bad := NewRawTool("bad", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) { panic("kaboom") })
	m := NewScripted(Step{Calls: []ToolCall{Call("1", "big", nil), Call("2", "bad", nil)}}, Step{Text: "ok"})
	if _, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{big, bad}, LoopConfig{MaxToolOutput: 11}, nil); err != nil {
		t.Fatal(err)
	}
	parts := m.Requests[1].Messages[2].Parts
	if c := parts[0].ToolResult.Content; !strings.Contains(c, "\nééééé\n[output truncated]\n") {
		t.Fatalf("truncation: %q", c)
	}
	if !parts[1].ToolResult.IsError || !strings.Contains(parts[1].ToolResult.Content, "\nerror: tool") {
		t.Fatalf("panic not recovered: %+v", parts[1].ToolResult)
	}
}

func TestRouterFallsBackOnRetryableError(t *testing.T) {
	down := NewScripted(Step{Err: &ProviderError{Provider: "anthropic", Status: 529, Retryable: true, Err: errors.New("overloaded")}})
	down.Ref = "anthropic/claude-sonnet-5-5"
	up := NewScripted(Step{Text: "hi", Usage: Usage{OutputTokens: 2}})
	up.Ref = "local/qwen3"
	r := NewRouter([]Model{down, up}, map[Tier][]string{TierStandard: {down.Ref, up.Ref}})
	var metered []string
	r.Meter = func(_ context.Context, _ *Request, model string, _ Usage) { metered = append(metered, model) }
	var observed []string
	r.Observe = func(ctx context.Context, _ *Request, model string) (context.Context, func(*Response, error)) {
		return ctx, func(_ *Response, err error) { observed = append(observed, fmt.Sprintf("%s:%v", model, err != nil)) }
	}
	resp, err := r.Generate(context.Background(), &Request{Tier: TierStandard}, nil)
	if err != nil || resp.Model != "local/qwen3" || resp.Message.Text() != "hi" {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if fmt.Sprint(metered) != "[local/qwen3]" {
		t.Fatalf("metered %v", metered)
	}
	// Every attempt is observed, the failed one included.
	if fmt.Sprint(observed) != "[anthropic/claude-sonnet-5-5:true local/qwen3:false]" {
		t.Fatalf("observed %v", observed)
	}
	if got := r.Providers(&Request{Tier: TierStandard}); fmt.Sprint(got) != "[anthropic local]" {
		t.Fatalf("providers %v", got)
	}
}

func TestRouterDoesNotFallBackOnBadRequest(t *testing.T) {
	bad := NewScripted(Step{Err: &ProviderError{Provider: "anthropic", Status: 400, Err: errors.New("bad")}})
	bad.Ref = "anthropic/a"
	next := NewScripted(Step{Text: "should not run"})
	next.Ref = "anthropic/b"
	r := NewRouter([]Model{bad, next}, map[Tier][]string{TierFast: {"anthropic/a", "anthropic/b"}})
	if _, err := r.Generate(context.Background(), &Request{Tier: TierFast}, nil); err == nil || next.Calls() != 0 {
		t.Fatalf("err %v, next calls %d", err, next.Calls())
	}
}

type streamThenFail struct{ Scripted }

func (s *streamThenFail) Generate(_ context.Context, _ *Request, on func(Event)) (*Response, error) {
	on(Event{Kind: EventText, Text: "partial"})
	return nil, &ProviderError{Provider: "x", Retryable: true, Err: errors.New("reset")}
}

func TestRouterDoesNotFallBackAfterStreaming(t *testing.T) {
	first := &streamThenFail{Scripted{Ref: "local/a", Caps: Capabilities{Tools: true}}}
	second := NewScripted(Step{Text: "dup"})
	second.Ref = "local/b"
	r := NewRouter([]Model{first, second}, map[Tier][]string{TierStandard: {"local/a", "local/b"}})
	if _, err := r.Generate(context.Background(), &Request{}, func(Event) {}); err == nil || second.Calls() != 0 {
		t.Fatalf("err %v second calls %d", err, second.Calls())
	}
}

func TestRouterBudgetAndToolCapability(t *testing.T) {
	noTools := NewScripted(Step{Text: "x"})
	noTools.Ref, noTools.Caps = "local/small", Capabilities{}
	r := NewRouter([]Model{noTools}, map[Tier][]string{TierStandard: {"local/small"}})
	if _, err := r.Generate(context.Background(), &Request{Tools: []ToolSpec{{Name: "t"}}}, nil); err == nil {
		t.Fatal("model without tools should be skipped")
	}
	r.Budget = func(context.Context, *Request) error { return errors.New("over cap") }
	if _, err := r.Generate(context.Background(), &Request{}, nil); err == nil || err.Error() != "over cap" {
		t.Fatalf("budget err %v", err)
	}
}

func TestPinnedBareModelIsAnthropic(t *testing.T) {
	m := NewScripted(Step{Text: "pinned"})
	m.Ref = "anthropic/claude-opus-5-5"
	r := NewRouter([]Model{m}, nil)
	resp, err := r.Generate(context.Background(), &Request{Model: "claude-opus-5-5"}, nil)
	if err != nil || resp.Message.Text() != "pinned" {
		t.Fatalf("resp %+v err %v", resp, err)
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		"LLM_TIER_STANDARD":  " anthropic/claude-sonnet-5-5 , local/qwen3-32b ",
		"LLM_LOCAL_BASE_URL": "http://ollama:11434/v1",
	}
	c := ConfigFromEnv(func(k string) string { return env[k] }, map[Tier]string{TierFast: "my-haiku", TierStandard: "ignored"})
	if fmt.Sprint(c.Tiers[TierStandard]) != "[anthropic/claude-sonnet-5-5 local/qwen3-32b]" {
		t.Fatalf("standard %v", c.Tiers[TierStandard])
	}
	if fmt.Sprint(c.Tiers[TierFast]) != "[my-haiku]" {
		t.Fatalf("legacy fast %v", c.Tiers[TierFast])
	}
	r, err := NewRouterFromConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Candidates(&Request{Tier: TierFast}); fmt.Sprint(got) != "[anthropic/my-haiku]" {
		t.Fatalf("fast candidates %v", got)
	}
	if got := r.Candidates(&Request{Tier: TierDeep}); fmt.Sprint(got) != "[anthropic/claude-opus-5-5]" {
		t.Fatalf("deep default %v", got)
	}
	if _, err := NewRouterFromConfig(Config{Tiers: map[Tier][]string{TierFast: {"local/x"}}}); err == nil {
		t.Fatal("local model without LLM_LOCAL_BASE_URL should fail")
	}
	if _, err := NewRouterFromConfig(Config{Tiers: map[Tier][]string{TierFast: {"gemini/x"}}}); err == nil {
		t.Fatal("unknown provider should fail")
	}
}

func TestComplete(t *testing.T) {
	m := NewScripted(Step{Text: "answer"}, Step{Stop: StopRefusal})
	got, err := Complete(context.Background(), m, TierFast, "sys", "q", 100)
	if err != nil || got != "answer" {
		t.Fatalf("got %q err %v", got, err)
	}
	if r := m.Requests[0]; r.System != "sys" || r.Tier != TierFast || r.MaxTokens != 100 || r.Messages[0].Text() != "q" {
		t.Fatalf("request %+v", r)
	}
	if _, err := Complete(context.Background(), m, TierFast, "", "q", 100); !errors.Is(err, ErrRefused) {
		t.Fatalf("refusal err %v", err)
	}
}
