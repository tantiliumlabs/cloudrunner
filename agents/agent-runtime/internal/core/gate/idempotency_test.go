package gate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

const allowDrain = `{"version":1,"autonomy":{"default":"act"},"rules":[{"name":"drain-ok","tools":["drain_node_action"],"decision":"allow"}]}`

func callAs(id string) context.Context {
	return llm.WithToolCall(context.Background(), llm.ToolCall{ID: id, Name: "drain_node_action"})
}

// A resumed run replays the model's call with the same ID: the change runs
// once and the replay gets the recorded result.
func TestChangeCallRunsOncePerCallID(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, allowDrain, drainTool(c))
	tool := g.Wrap(drainTool(c), sre)
	in := json.RawMessage(`{"node_name":"n1"}`)
	first := tool.Call(callAs("toolu_1"), in)
	again := tool.Call(callAs("toolu_1"), in)
	if c.n.Load() != 1 || first.IsError || again.Content != first.Content {
		t.Fatalf("executed %d; first %+v; replay %+v", c.n.Load(), first, again)
	}
	// A new call (new ID) is a new decision by the model, and runs.
	if tool.Call(callAs("toolu_2"), in); c.n.Load() != 2 {
		t.Fatalf("new call ID executed %d times in total, want 2", c.n.Load())
	}
	// The same ID with a different payload is refused.
	if out := tool.Call(callAs("toolu_1"), json.RawMessage(`{"node_name":"n9"}`)); !out.IsError || c.n.Load() != 2 {
		t.Fatalf("reused ID: %+v executed %d", out, c.n.Load())
	}
}

// A change that started before the run was interrupted, and never recorded
// an outcome, is not run again.
func TestInterruptedChangeIsNotRepeated(t *testing.T) {
	c := &counter{}
	g, repo := newGate(t, allowDrain, drainTool(c))
	in := json.RawMessage(`{"node_name":"n1"}`)
	_, hash, _ := Canonical(in)
	if _, created, err := repo.BeginCall(context.Background(), domain.ToolCallKey{RunID: sre.ID, CallID: "toolu_1", Tool: "drain_node_action", PayloadHash: hash}); err != nil || !created {
		t.Fatalf("begin: %v %v", created, err)
	}
	out := g.Wrap(drainTool(c), sre).Call(callAs("toolu_1"), in)
	if !out.IsError || !strings.Contains(out.Content, "may or may not have been made") || c.n.Load() != 0 {
		t.Fatalf("interrupted change: %+v executed %d", out, c.n.Load())
	}
}

// A proposal replayed after it was approved does not ask a person again.
func TestReplayedProposalAfterApproval(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c))
	tool := g.Wrap(drainTool(c), sre)
	in := json.RawMessage(`{"node_name":"n1"}`)
	first := tool.Call(callAs("toolu_1"), in)
	var body struct {
		ID string `json:"approval_id"`
	}
	_ = json.Unmarshal([]byte(first.Content), &body)
	a, _ := g.repo.GetApproval(context.Background(), body.ID)
	if _, err := g.Approve(context.Background(), domain.Approver{ID: "s"}, a.ID, a.PayloadHash, ""); err != nil {
		t.Fatal(err)
	}
	again := tool.Call(callAs("toolu_1"), in)
	if again.Content != first.Content || c.n.Load() != 1 {
		t.Fatalf("replay: %+v executed %d", again, c.n.Load())
	}
	all, _ := g.repo.ListApprovals(context.Background(), ports.ApprovalFilter{RunID: sre.ID})
	if len(all) != 1 {
		t.Fatalf("approvals = %d, want 1", len(all))
	}
}
