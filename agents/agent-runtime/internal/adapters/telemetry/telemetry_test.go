package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func attrs(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[kv.Key] = kv.Value
	}
	return m
}

// A run traced end to end: invoke_agent wraps a chat span per model attempt
// (failed fallback attempts included) and an execute_tool span per tool call.
func TestGenAISpans(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))

	overloaded := llm.Step{Err: &llm.ProviderError{Provider: "anthropic", Status: 529, Retryable: true, Err: errors.New("overloaded")}}
	down := llm.NewScripted(overloaded, overloaded) // fails on both turns
	down.Ref = "anthropic/claude-sonnet-5-5"
	up := llm.NewScripted(
		llm.Step{Calls: []llm.ToolCall{llm.Call("1", "get_cluster_health", nil)}, Usage: llm.Usage{InputTokens: 100, CacheReadTokens: 50, OutputTokens: 10}},
		llm.Step{Text: "healthy", Usage: llm.Usage{InputTokens: 120, OutputTokens: 5}},
	)
	up.Ref = "local/qwen3"
	router := llm.NewRouter([]llm.Model{down, up}, map[llm.Tier][]string{llm.TierStandard: {down.Ref, up.Ref}})
	router.Observe = ObserveModel

	health := llm.NewRawTool("get_cluster_health", "health", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) { return "ok", nil })
	traced := tracedTool{health}

	ctx, span := StartAgent(context.Background(), AgentSpan{Agent: "sre_orchestrator", RunID: "run-1", Tenant: "t1", Trigger: "auto", Attempt: 2})
	res, err := llm.RunLoop(ctx, router, llm.Request{Tier: llm.TierStandard, MaxTokens: 1000, Messages: []llm.Message{llm.UserText("check")}}, []llm.Tool{traced}, llm.LoopConfig{}, nil)
	EndAgent(span, res, err)
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string][]sdktrace.ReadOnlySpan{}
	for _, s := range rec.Ended() {
		byName[s.Name()] = append(byName[s.Name()], s)
	}
	agent := byName["invoke_agent sre_orchestrator"]
	if len(agent) != 1 {
		t.Fatalf("spans: %v", byName)
	}
	a := attrs(agent[0])
	if a["gen_ai.operation.name"].AsString() != "invoke_agent" || a["gen_ai.conversation.id"].AsString() != "run-1" ||
		a["tantilium.tenant_id"].AsString() != "t1" || a["tantilium.run.attempt"].AsInt64() != 2 ||
		a["gen_ai.usage.input_tokens"].AsInt64() != 270 || a["gen_ai.usage.output_tokens"].AsInt64() != 15 {
		t.Fatalf("agent attrs %v", a)
	}
	failed := byName["chat claude-sonnet-5-5"]
	if len(failed) != 2 || attrs(failed[0])["error.type"].AsString() != "529" || attrs(failed[0])["gen_ai.provider.name"].AsString() != "anthropic" {
		t.Fatalf("failed attempt span %v", byName)
	}
	served := byName["chat qwen3"]
	if len(served) != 2 {
		t.Fatalf("served spans %d", len(served))
	}
	c := attrs(served[0])
	if c["gen_ai.provider.name"].AsString() != "local" || c["gen_ai.request.max_tokens"].AsInt64() != 1000 ||
		c["gen_ai.usage.cache_read.input_tokens"].AsInt64() != 50 || c["gen_ai.response.finish_reasons"].AsStringSlice()[0] != "tool_use" {
		t.Fatalf("chat attrs %v", c)
	}
	tool := byName["execute_tool get_cluster_health"]
	if len(tool) != 1 || attrs(tool[0])["tantilium.tool.effect"].AsString() != "read_only" {
		t.Fatalf("tool span %v", byName)
	}
	for _, s := range append(append(failed, served...), tool...) {
		if s.Parent().SpanID() != agent[0].SpanContext().SpanID() {
			t.Fatalf("%s is not a child of invoke_agent", s.Name())
		}
	}
}

type tracedTool struct{ llm.Tool }

func (t tracedTool) Call(ctx context.Context, in json.RawMessage) llm.ToolOutput {
	ctx, end := StartTool(ctx, t.Spec().Name, t.Effect())
	out := t.Tool.Call(ctx, in)
	end(out)
	return out
}
