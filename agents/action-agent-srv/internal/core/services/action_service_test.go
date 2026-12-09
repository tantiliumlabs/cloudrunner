package services

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

type fakeRepo struct {
	mu   sync.Mutex
	rows map[string]domain.ActionRequest
}

func newFakeRepo() *fakeRepo { return &fakeRepo{rows: map[string]domain.ActionRequest{}} }

func (r *fakeRepo) Save(_ context.Context, req *domain.ActionRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows[req.ID] = *req
	return nil
}

func (r *fakeRepo) Update(ctx context.Context, req *domain.ActionRequest) error {
	return r.Save(ctx, req)
}

func (r *fakeRepo) List(_ context.Context, _ string, _ int) ([]*domain.ActionRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*domain.ActionRequest, 0, len(r.rows))
	for _, row := range r.rows {
		row := row
		out = append(out, &row)
	}
	return out, nil
}

func (r *fakeRepo) Get(_ context.Context, id string) (*domain.ActionRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[id]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

type fakeExecutor struct {
	mu    sync.Mutex
	calls []string
}

func (e *fakeExecutor) record(call string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
	return nil
}

func (e *fakeExecutor) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

func (e *fakeExecutor) ScaleDeployment(_ context.Context, ns, name string, _ int32) error {
	return e.record("scale " + ns + "/" + name)
}
func (e *fakeExecutor) RestartPod(_ context.Context, ns, name string) error {
	return e.record("restart " + ns + "/" + name)
}
func (e *fakeExecutor) CordonNode(_ context.Context, name string) error {
	return e.record("cordon " + name)
}
func (e *fakeExecutor) UncordonNode(_ context.Context, name string) error {
	return e.record("uncordon " + name)
}
func (e *fakeExecutor) DrainNode(_ context.Context, name string) error {
	return e.record("drain " + name)
}
func (e *fakeExecutor) RollbackDeployment(_ context.Context, ns, name string) error {
	return e.record("rollback " + ns + "/" + name)
}

type fakePublisher struct {
	mu       sync.Mutex
	outcomes []domain.ActionOutcome
}

func (p *fakePublisher) Publish(_ context.Context, o *domain.ActionOutcome) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outcomes = append(p.outcomes, *o)
	return nil
}
func (p *fakePublisher) Close() {}

func decisionMsg(decisions ...domain.Decision) *domain.DecisionMessage {
	return &domain.DecisionMessage{ResultID: "r1", ClusterID: "c1", Result: domain.AnalysisResult{Decisions: decisions}}
}

func onlyRow(t *testing.T, repo *fakeRepo) domain.ActionRequest {
	t.Helper()
	rows, _ := repo.List(context.Background(), "", 0)
	if len(rows) != 1 {
		t.Fatalf("want 1 action request, got %d", len(rows))
	}
	return *rows[0]
}

func TestAutoApprovedWriteIsQueuedNotExecuted(t *testing.T) {
	repo, exec := newFakeRepo(), &fakeExecutor{}
	svc := NewActionService(repo, exec, &fakePublisher{})

	err := svc.ProcessDecision(context.Background(), decisionMsg(domain.Decision{
		ID: "d1", Type: "restart", AutoApprove: true,
		Target: domain.Target{Kind: "Pod", Name: "api-123", Namespace: "shop"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // the old code executed in a goroutine
	if exec.count() != 0 {
		t.Fatalf("auto_approve decision executed without a person: %v", exec.calls)
	}
	row := onlyRow(t, repo)
	if row.Status != domain.ActionStatusPending || row.ActionType != domain.ActionRestartPod {
		t.Fatalf("want pending restart_pod, got %s %s", row.Status, row.ActionType)
	}
	pending, _ := svc.ListPending(context.Background(), "")
	if len(pending) != 1 {
		t.Fatalf("auto_approve decision missing from the approval list")
	}
}

func TestDecisionTypesMapToActionTypes(t *testing.T) {
	cases := map[string]domain.ActionType{
		"scale":            domain.ActionScaleDeployment,
		"restart":          domain.ActionRestartPod,
		"cordon":           domain.ActionCordonNode,
		"scale_deployment": domain.ActionScaleDeployment,
		"restart_pod":      domain.ActionRestartPod,
		"cordon_node":      domain.ActionCordonNode,
	}
	for in, want := range cases {
		d := domain.Decision{ID: "d", Type: in, Target: domain.Target{Name: "x", Namespace: "ns"}}
		got := NewQueuedRequest(decisionMsg(d), d, time.Now())
		if got.ActionType != want || got.Status != domain.ActionStatusPending {
			t.Errorf("%s: want pending %s, got %s %s (%s)", in, want, got.Status, got.ActionType, got.Error)
		}
	}
}

func TestUnrunnableDecisionsAreSkippedWithAReason(t *testing.T) {
	cases := []struct {
		name string
		d    domain.Decision
	}{
		{"unknown type", domain.Decision{Type: "reboot_cluster", Target: domain.Target{Name: "x", Namespace: "ns"}}},
		{"drain from queue", domain.Decision{Type: "drain_node", Target: domain.Target{Name: "node-1"}}},
		{"no target name", domain.Decision{Type: "scale", Target: domain.Target{Kind: "Deployment", Namespace: "c1"}}},
		{"no namespace", domain.Decision{Type: "restart", Target: domain.Target{Kind: "Pod", Name: "p"}}},
	}
	for _, c := range cases {
		got := NewQueuedRequest(decisionMsg(c.d), c.d, time.Now())
		if got.Status != domain.ActionStatusSkipped || got.Error == "" {
			t.Errorf("%s: want skipped with a reason, got %s %q", c.name, got.Status, got.Error)
		}
	}
}

func TestNotifyIsNotReportedAsSuccess(t *testing.T) {
	repo, exec, pub := newFakeRepo(), &fakeExecutor{}, &fakePublisher{}
	svc := NewActionService(repo, exec, pub)

	_ = svc.ProcessDecision(context.Background(), decisionMsg(domain.Decision{ID: "d1", Type: "notify", AutoApprove: true, Reason: "z-score"}))

	row := onlyRow(t, repo)
	if row.Status != domain.ActionStatusSkipped || row.Error != NotifyNotDelivered {
		t.Fatalf("want skipped/not delivered, got %s %q", row.Status, row.Error)
	}
	if len(pub.outcomes) != 1 || pub.outcomes[0].Status != domain.ActionStatusSkipped {
		t.Fatalf("feedback should hear skipped, got %+v", pub.outcomes)
	}
}

func TestApprovedActionRunsAndUnknownTypeFails(t *testing.T) {
	repo, exec, pub := newFakeRepo(), &fakeExecutor{}, &fakePublisher{}
	svc := NewActionService(repo, exec, pub)

	ok := &domain.ActionRequest{ID: "a1", ActionType: domain.ActionScaleDeployment, TargetName: "web", Namespace: "shop", Status: domain.ActionStatusPending}
	bad := &domain.ActionRequest{ID: "a2", ActionType: "teleport", TargetName: "web", Status: domain.ActionStatusPending}
	_ = repo.Save(context.Background(), ok)
	_ = repo.Save(context.Background(), bad)

	svc.execute(context.Background(), ok)
	svc.execute(context.Background(), bad)

	if exec.count() != 1 {
		t.Fatalf("want 1 executor call, got %v", exec.calls)
	}
	if got, _ := repo.Get(context.Background(), "a1"); got.Status != domain.ActionStatusSuccess {
		t.Fatalf("approved scale: want success, got %s", got.Status)
	}
	if got, _ := repo.Get(context.Background(), "a2"); got.Status != domain.ActionStatusFailed || got.Error == "" {
		t.Fatalf("unknown type: want failed with error, got %s %q", got.Status, got.Error)
	}
}
