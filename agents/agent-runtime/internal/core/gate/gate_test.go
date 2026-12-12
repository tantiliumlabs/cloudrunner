package gate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/policy"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

type counter struct{ n atomic.Int32 }

func drainTool(c *counter) llm.Tool {
	return llm.WithEffect(llm.NewRawTool("drain_node_action", "drain", llm.EmptySchema, func(_ context.Context, in json.RawMessage) (string, error) {
		c.n.Add(1)
		return "drained " + string(in), nil
	}), llm.EffectWrite)
}

func readTool() llm.Tool {
	return llm.NewRawTool("get_cluster_health", "health", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return "ok", nil
	})
}

func noAliases(string) (string, bool) { return "", false }

func newGate(t *testing.T, doc string, catalogue ...llm.Tool) (*Gate, *MemoryRepository) {
	t.Helper()
	p := policy.Default().WithAgents(map[string]string{"sre-orchestrator": "propose"}, noAliases)
	if doc != "" {
		var err error
		if p, err = policy.Parse([]byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewMemoryRepository()
	planners := map[string]PlanFunc{"drain_node_action": func(_ context.Context, in json.RawMessage) (string, error) {
		return "would drain " + string(in), nil
	}}
	return New(p, repo, catalogue, planners), repo
}

var sre = Run{ID: "run-1", Agent: "sre-orchestrator", Trigger: "manual"}

func proposeDrain(t *testing.T, g *Gate, c *counter, run Run) *domain.Approval {
	t.Helper()
	out := g.Wrap(drainTool(c), run).Call(context.Background(), json.RawMessage(`{ "node_name" : "n1" }`))
	if out.IsError || !strings.Contains(out.Content, "pending_approval") || c.n.Load() != 0 {
		t.Fatalf("proposal: %+v (executed %d)", out, c.n.Load())
	}
	var body struct {
		ID string `json:"approval_id"`
	}
	_ = json.Unmarshal([]byte(out.Content), &body)
	a, err := g.repo.GetApproval(context.Background(), body.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestProposalIsBoundToCanonicalPayload(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c))
	a := proposeDrain(t, g, c, sre)
	if a.Payload != `{"node_name":"n1"}` || len(a.PayloadHash) != 64 || a.Plan != `would drain {"node_name":"n1"}` || a.Status != domain.ApprovalPending {
		t.Fatalf("approval %+v", a)
	}
	if a.ExpiresAt.Sub(a.CreatedAt) != 24*time.Hour || a.Rule != "writes-need-a-person" {
		t.Fatalf("ttl/rule %+v", a)
	}
}

func TestApproveExecutesExactlyOnce(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c))
	a := proposeDrain(t, g, c, sre)
	staff := domain.Approver{ID: "u-staff"}

	if _, err := g.Approve(context.Background(), staff, a.ID, "deadbeef", ""); !errors.Is(err, domain.ErrApprovalHashMismatch) {
		t.Fatalf("wrong hash: %v", err)
	}
	var wg sync.WaitGroup
	var wins atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Approve(context.Background(), staff, a.ID, a.PayloadHash, "looks right"); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || c.n.Load() != 1 {
		t.Fatalf("wins %d executions %d", wins.Load(), c.n.Load())
	}
	got, _ := g.GetApproval(context.Background(), staff, a.ID)
	if got.Status != domain.ApprovalExecuted || got.DecidedBy != "u-staff" || got.Result != `drained {"node_name":"n1"}` {
		t.Fatalf("after approve %+v", got)
	}
}

func TestRejectExpiryAndTampering(t *testing.T) {
	c := &counter{}
	g, repo := newGate(t, "", drainTool(c))
	staff := domain.Approver{ID: "s"}

	a := proposeDrain(t, g, c, sre)
	if got, err := g.Reject(context.Background(), staff, a.ID, "not now"); err != nil || got.Status != domain.ApprovalRejected {
		t.Fatalf("reject %+v %v", got, err)
	}
	if _, err := g.Approve(context.Background(), staff, a.ID, a.PayloadHash, ""); !errors.Is(err, domain.ErrApprovalNotPending) {
		t.Fatalf("approve after reject: %v", err)
	}

	b := proposeDrain(t, g, c, sre)
	g.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if _, err := g.Approve(context.Background(), staff, b.ID, b.PayloadHash, ""); !errors.Is(err, domain.ErrApprovalNotPending) {
		t.Fatalf("expired: %v", err)
	}
	g.now = time.Now

	d := proposeDrain(t, g, c, sre)
	tampered := *d
	tampered.Payload = `{"node_name":"n2"}`
	_ = repo.CreateApproval(context.Background(), &tampered) // overwrite the stored payload
	if _, err := g.Approve(context.Background(), staff, d.ID, d.PayloadHash, ""); !errors.Is(err, domain.ErrApprovalHashMismatch) {
		t.Fatalf("tampered payload: %v", err)
	}
	if c.n.Load() != 0 {
		t.Fatalf("executed %d", c.n.Load())
	}
}

func TestTenantIsolation(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c))
	a := proposeDrain(t, g, c, Run{ID: "r", Agent: "sre-orchestrator", Trigger: "manual", TenantID: "acme", Tenant: true})
	other := domain.Approver{ID: "x", Customer: true, TenantID: "globex"}
	if _, err := g.Approve(context.Background(), other, a.ID, a.PayloadHash, ""); !errors.Is(err, domain.ErrApprovalNotFound) {
		t.Fatalf("other tenant approve: %v", err)
	}
	if list, _ := g.ListApprovals(context.Background(), other, ports.ApprovalFilter{}); len(list) != 0 {
		t.Fatalf("other tenant sees %d", len(list))
	}
	owner := domain.Approver{ID: "y", Customer: true, TenantID: "acme"}
	if list, _ := g.ListApprovals(context.Background(), owner, ports.ApprovalFilter{}); len(list) != 1 {
		t.Fatalf("owner sees %d", len(list))
	}
	if _, err := g.Approve(context.Background(), owner, a.ID, a.PayloadHash, ""); err != nil || c.n.Load() != 1 {
		t.Fatalf("owner approve: %v", err)
	}
}

func TestDecisions(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c), readTool())
	if out := g.Wrap(readTool(), sre).Call(context.Background(), nil); out.Content != "ok" {
		t.Fatalf("read: %+v", out)
	}
	cost := Run{ID: "r", Agent: "cost-optimizer", Trigger: "manual"}
	if out := g.Wrap(drainTool(c), cost).Call(context.Background(), json.RawMessage(`{"node_name":"n1"}`)); !out.IsError || !strings.Contains(out.Content, "denied") {
		t.Fatalf("observe agent: %+v", out)
	}
	rb := llm.WithEffect(llm.NewRawTool("rollback_deployment", "rb", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		c.n.Add(1)
		return "", nil
	}), llm.EffectWrite)
	if out := g.Wrap(rb, sre).Call(context.Background(), json.RawMessage(`{"namespace":"kube-system","deployment_name":"coredns"}`)); !out.IsError {
		t.Fatalf("system namespace: %+v", out)
	}
	if got := g.Offer("cost-optimizer", []llm.Tool{readTool(), drainTool(c)}); len(got) != 1 {
		t.Fatalf("observe agent offered %d tools", len(got))
	}
	if got := g.Offer("sre-orchestrator", []llm.Tool{readTool(), drainTool(c)}); len(got) != 2 {
		t.Fatalf("propose agent offered %d tools", len(got))
	}
	if c.n.Load() != 0 {
		t.Fatal("something executed")
	}
}

func TestActAutonomyAllowsManualOnly(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, `{"version":1,"autonomy":{"default":"act"},"rules":[{"name":"drain-ok","tools":["drain_node_action"],"decision":"allow"}]}`, drainTool(c))
	if out := g.Wrap(drainTool(c), Run{Agent: "a", Trigger: "manual"}).Call(context.Background(), json.RawMessage(`{"node_name":"n1"}`)); out.IsError || c.n.Load() != 1 {
		t.Fatalf("manual act: %+v", out)
	}
	if out := g.Wrap(drainTool(c), Run{Agent: "a", Trigger: "auto"}).Call(context.Background(), json.RawMessage(`{"node_name":"n1"}`)); !strings.Contains(out.Content, "pending_approval") || c.n.Load() != 1 {
		t.Fatalf("auto act must propose: %+v", out)
	}
}

func TestPolicyChangeBlocksOldProposal(t *testing.T) {
	c := &counter{}
	g, _ := newGate(t, "", drainTool(c))
	a := proposeDrain(t, g, c, sre)
	strict, _ := policy.Parse([]byte(`{"version":1,"autonomy":{"default":"propose"},"rules":[{"name":"freeze","effects":["write"],"decision":"deny","reason":"change freeze"}]}`))
	g.policy = strict
	if _, err := g.Approve(context.Background(), domain.Approver{ID: "s"}, a.ID, a.PayloadHash, ""); !errors.Is(err, domain.ErrDeniedByPolicy) || c.n.Load() != 0 {
		t.Fatalf("freeze: %v executed %d", err, c.n.Load())
	}
}

// A retried run proposes the same change again: it gets the same approval
// back, while a different change or another run gets its own.
func TestRetriedRunDoesNotDuplicateProposals(t *testing.T) {
	c := &counter{}
	g, repo := newGate(t, "", drainTool(c))
	first := proposeDrain(t, g, c, sre)
	again := proposeDrain(t, g, c, sre)
	if again.ID != first.ID {
		t.Fatalf("retry made a second approval: %s vs %s", again.ID, first.ID)
	}
	other := proposeDrain(t, g, c, Run{ID: "run-2", Agent: "sre-orchestrator", Trigger: "manual"})
	if other.ID == first.ID {
		t.Fatal("another run reused the approval")
	}
	g.Wrap(drainTool(c), sre).Call(context.Background(), json.RawMessage(`{"node_name":"n2"}`))
	all, _ := repo.ListApprovals(context.Background(), ports.ApprovalFilter{RunID: sre.ID})
	if len(all) != 2 {
		t.Fatalf("run-1 approvals = %d, want 2 (n1 once, n2)", len(all))
	}
}

// Once a run has read text that looks written to steer it, a change that the
// policy would have let through needs a person, who is told why.
func TestSuspicionTakesAutonomyAway(t *testing.T) {
	doc := `{"version":1,"autonomy":{"sre-orchestrator":"act"},"rules":[{"name":"ok","effects":["write"],"decision":"allow"}]}`
	c := &counter{}
	g, repo := newGate(t, doc, drainTool(c), readTool())
	run := sre
	run.Suspicion = &Suspicion{}
	drain := g.Wrap(drainTool(c), run)

	if out := drain.Call(context.Background(), json.RawMessage(`{"node_name":"n1"}`)); out.IsError || c.n.Load() != 1 {
		t.Fatalf("before: %+v executed %d", out, c.n.Load())
	}
	run.Suspicion.Add("get_incidents")
	run.Suspicion.Add("get_incidents")
	if out := drain.Call(context.Background(), json.RawMessage(`{"node_name":"n2"}`)); !strings.Contains(out.Content, "pending_approval") || c.n.Load() != 1 {
		t.Fatalf("after: %+v executed %d", out, c.n.Load())
	}
	list, _ := repo.ListApprovals(context.Background(), ports.ApprovalFilter{})
	if len(list) != 1 || !strings.Contains(list[0].Reason, "instructions to an AI (from get_incidents)") {
		t.Fatalf("approvals %+v", list)
	}
	if out := g.Wrap(readTool(), run).Call(context.Background(), nil); out.Content != "ok" {
		t.Fatalf("reading must still work: %+v", out)
	}
}

func TestSuspicionNeverLiftsADenial(t *testing.T) {
	c := &counter{}
	g, repo := newGate(t, `{"version":1,"autonomy":{"sre-orchestrator":"act"},"rules":[{"name":"no","effects":["write"],"decision":"deny","reason":"never"}]}`, drainTool(c))
	run := sre
	run.Suspicion = &Suspicion{}
	run.Suspicion.Add("get_incidents")
	out := g.Wrap(drainTool(c), run).Call(context.Background(), json.RawMessage(`{"node_name":"n1"}`))
	if !out.IsError || !strings.Contains(out.Content, "denied by policy") {
		t.Fatalf("%+v", out)
	}
	if list, _ := repo.ListApprovals(context.Background(), ports.ApprovalFilter{}); len(list) != 0 {
		t.Fatalf("approvals %+v", list)
	}
}
