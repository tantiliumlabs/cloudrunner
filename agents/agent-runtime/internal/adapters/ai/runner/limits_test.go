package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

type runUsage struct {
	ports.UsageRepository
	total domain.UsageTotal
}

func (u *runUsage) RunTotals(context.Context, string) (domain.UsageTotal, string, error) {
	return u.total, "", nil
}

// The agent's spend limit stops the run before the next model call, with a
// message for the person.
func TestExecuteStopsAtTheSpendLimit(t *testing.T) {
	cfg, _ := agents.Config(domain.AgentTypeSRE)
	if cfg.MaxCostUSD <= 0 || cfg.MaxTokens <= 0 || cfg.MaxDuration <= 0 {
		t.Fatalf("sre-orchestrator has no run limits: %+v", cfg)
	}
	m := llm.NewScripted(
		llm.Step{Calls: []llm.ToolCall{llm.Call("c1", "get_cluster_health", nil)}},
		llm.Step{Text: "never asked"},
	)
	r, _ := newTestRunner(t, m, nil)
	u := &runUsage{}
	r.SetLimits(u, 0)
	var labels usage.Attribution
	inner := r.gateway
	r.gateway = probe{Model: inner, onCall: func(ctx context.Context) {
		labels = *usage.From(ctx)
		u.total.CostUSD = cfg.MaxCostUSD // the first call spends it all
	}}
	run := &domain.AgentRun{ID: "run-l", AgentType: domain.AgentTypeSRE, Prompt: "x", Trigger: "manual", StartedAt: time.Now()}
	sink := make(chan domain.SSEEvent, 64)
	err := r.Execute(context.Background(), run, sink)
	drain(sink)
	var ue *domain.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "spending limit") || len(m.Requests) != 1 {
		t.Fatalf("err %v, model calls %d", err, len(m.Requests))
	}
	if labels.RunMaxCostUSD != cfg.MaxCostUSD || labels.RunMaxTokens != cfg.MaxTokens {
		t.Fatalf("limits not sent to the gateway: %+v", labels)
	}
}

// The time limit counts from the run's start, so a late attempt stops.
func TestExecuteStopsAtTheTimeLimit(t *testing.T) {
	cfg, _ := agents.Config(domain.AgentTypeSRE)
	m := llm.NewScripted(llm.Step{Text: "never asked"})
	r, _ := newTestRunner(t, m, nil)
	run := &domain.AgentRun{ID: "run-t", AgentType: domain.AgentTypeSRE, Prompt: "x", Trigger: "manual", StartedAt: time.Now().Add(-cfg.MaxDuration - time.Second)}
	sink := make(chan domain.SSEEvent, 8)
	err := r.Execute(context.Background(), run, sink)
	drain(sink)
	var ue *domain.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "time limit") || len(m.Requests) != 0 {
		t.Fatalf("err %v, model calls %d", err, len(m.Requests))
	}
}

// A long run clears old tool outputs and tells the live view.
func TestExecuteCompactsLongRuns(t *testing.T) {
	step := func(id string, in int64) llm.Step {
		return llm.Step{Calls: []llm.ToolCall{llm.Call(id, "get_cluster_health", nil)}, Usage: llm.Usage{InputTokens: in}}
	}
	m := llm.NewScripted(step("1", 100), step("2", 100), step("3", 100), step("4", 900), llm.Step{Text: "done"})
	r, _ := newTestRunner(t, m, nil)
	r.SetLimits(nil, 1000)
	run := &domain.AgentRun{ID: "run-c", AgentType: domain.AgentTypeSRE, Prompt: "x", Trigger: "manual", StartedAt: time.Now()}
	sink := make(chan domain.SSEEvent, 64)
	if err := r.Execute(context.Background(), run, sink); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range drain(sink) {
		found = found || e.Type == "compact"
	}
	if !found {
		t.Fatal("no compact event")
	}
}

type probe struct {
	llm.Model
	onCall func(ctx context.Context)
}

func (p probe) Generate(ctx context.Context, req *llm.Request, onEvent func(llm.Event)) (*llm.Response, error) {
	p.onCall(ctx)
	return p.Model.Generate(ctx, req, onEvent)
}
