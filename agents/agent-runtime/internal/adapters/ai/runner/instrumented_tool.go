package runner

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/telemetry"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// instrumentedTool wraps a tool to emit SSE events and persist tool calls to DB.
type instrumentedTool struct {
	inner llm.Tool
	runID string
	// targetNamespace is non-empty only for a customer-triggered run.
	// See injectTenantTarget.
	targetNamespace string
	sseSink         chan<- domain.SSEEvent
	repo            ports.RunRepository
}

func wrapTool(t llm.Tool, runID, targetNamespace string, sink chan<- domain.SSEEvent, repo ports.RunRepository) llm.Tool {
	return &instrumentedTool{inner: t, runID: runID, targetNamespace: targetNamespace, sseSink: sink, repo: repo}
}

func (t *instrumentedTool) Spec() llm.ToolSpec { return t.inner.Spec() }
func (t *instrumentedTool) Effect() llm.Effect { return t.inner.Effect() }

func (t *instrumentedTool) Call(ctx context.Context, input json.RawMessage) llm.ToolOutput {
	name := t.inner.Spec().Name
	if t.targetNamespace != "" {
		injected, ok := injectTenantTarget(name, t.targetNamespace, input)
		if !ok {
			// Unreachable in practice -- streaming_runner.go's tenant-safe
			// filtering already excludes any tool this can't deterministically
			// scope before it's ever wrapped for a tenant run. Fail closed
			// rather than execute unscoped if that filtering is ever bypassed.
			return llm.ToolOutput{Content: "error: tool not permitted for a tenant-scoped run", IsError: true}
		}
		input = injected
	}

	t.sseSink <- domain.SSEEvent{
		Type:  "tool_call",
		RunID: t.runID,
		Payload: map[string]any{
			"tool":  name,
			"input": string(input),
		},
	}

	start := time.Now()
	ctx, endSpan := telemetry.StartTool(ctx, name, t.inner.Effect())
	out := t.inner.Call(ctx, input)
	endSpan(out)
	elapsed := time.Since(start).Milliseconds()

	_ = t.repo.SaveToolCall(ctx, &domain.AgentToolCall{
		ID:         uuid.New().String(),
		RunID:      t.runID,
		ToolName:   name,
		Input:      string(input),
		Output:     out.Content,
		DurationMs: elapsed,
		CreatedAt:  time.Now().UTC(),
	})

	eventType := "tool_result"
	if out.IsError {
		eventType = "tool_error"
	}
	t.sseSink <- domain.SSEEvent{
		Type:  eventType,
		RunID: t.runID,
		Payload: map[string]any{
			"tool":        name,
			"output":      out.Content,
			"duration_ms": elapsed,
		},
	}

	return out
}

// injectTenantTarget deterministically overrides whatever namespace/
// cluster_id the LLM chose (or omitted) with the tenant's own
// TargetNamespace, for a tenant-triggered run -- the LLM no longer gets to
// pick a target from prompt content. Returns ok=false for a tool outside
// tools.NamespaceParamTools/ClusterIDParamTools, meaning it must not be
// executed at all for this run.
func injectTenantTarget(toolName, targetNamespace string, input json.RawMessage) (json.RawMessage, bool) {
	var key string
	switch {
	case tools.NamespaceParamTools[toolName]:
		key = "namespace"
	case tools.ClusterIDParamTools[toolName]:
		key = "cluster_id"
	default:
		return nil, false
	}

	params := map[string]any{}
	if len(input) > 0 {
		_ = json.Unmarshal(input, &params)
	}
	params[key] = targetNamespace

	out, err := json.Marshal(params)
	if err != nil {
		// Fail closed rather than fall back to the original (unscoped)
		// input -- shouldn't happen since params only ever holds
		// JSON-decoded values plus one string, but an unscoped call must
		// never execute silently.
		return nil, false
	}
	return out, true
}
