package runner

import (
	"context"
	"errors"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// A run interrupted after a completed step carries on from it on the next
// attempt: the model sees the earlier turns, the finished tool call is not
// run again, and the step counts against the agent's limit.
func TestExecuteResumesFromCheckpoint(t *testing.T) {
	first := llm.NewScripted(
		llm.Step{Text: "Checking health.", Calls: []llm.ToolCall{llm.Call("toolu_1", "get_cluster_health", nil)}},
		llm.Step{Err: errors.New("pod lost")},
	)
	r, repo := newTestRunner(t, first, nil)
	run := &domain.AgentRun{ID: "run-r", AgentType: domain.AgentTypeSRE, Prompt: "check", Trigger: "manual", Attempts: 1}
	sink := make(chan domain.SSEEvent, 64)
	if err := r.Execute(context.Background(), run, sink); err == nil {
		t.Fatal("want the first attempt to fail")
	}
	drain(sink)
	if repo.cp == nil || repo.cpIter != 1 || repo.cpSave != 2 {
		t.Fatalf("checkpoint iter %d saves %d", repo.cpIter, repo.cpSave)
	}
	toolRuns := len(repo.calls)

	// Next attempt, on another model instance (another replica).
	second := llm.NewScripted(llm.Step{Text: "Healthy."})
	second.Ref = "anthropic/claude-sonnet-5-5"
	r.gateway = llm.NewRouter([]llm.Model{second}, map[llm.Tier][]string{
		llm.TierFast: {second.Name()}, llm.TierStandard: {second.Name()}, llm.TierDeep: {second.Name()},
	})
	run.Attempts = 2
	sink = make(chan domain.SSEEvent, 64)
	if err := r.Execute(context.Background(), run, sink); err != nil {
		t.Fatal(err)
	}
	events := drain(sink)
	if run.Summary != "Healthy." {
		t.Fatalf("summary %q", run.Summary)
	}
	if len(repo.calls) != toolRuns {
		t.Fatalf("finished tool call ran again (%d records, want %d)", len(repo.calls), toolRuns)
	}
	msgs := second.Requests[0].Messages
	if len(msgs) != 3 || msgs[1].Role != llm.RoleAssistant || msgs[2].Parts[0].ToolResult == nil || msgs[2].Parts[0].ToolResult.CallID != "toolu_1" {
		t.Fatalf("resumed conversation %+v", msgs)
	}
	resumed := false
	for _, e := range events {
		resumed = resumed || e.Type == "resume"
	}
	if !resumed {
		t.Fatal("no resume event for the live view")
	}
}
