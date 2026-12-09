package services_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/services"
)

// fakeRepo implements ports.AnomalyRepository, exercising only the
// RemediationLog methods Retry actually touches.
type fakeRepo struct {
	mu           sync.Mutex
	remediations map[string]*domain.RemediationLog
	updates      chan *domain.RemediationLog
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		remediations: map[string]*domain.RemediationLog{},
		updates:      make(chan *domain.RemediationLog, 10),
	}
}

func (f *fakeRepo) SaveEvent(ctx context.Context, event *domain.AnomalyEvent) error { return nil }
func (f *fakeRepo) ListEvents(ctx context.Context, clusterID, namespace, severity string, start, end time.Time, limit int) ([]domain.AnomalyEvent, error) {
	return nil, nil
}
func (f *fakeRepo) GetEvent(ctx context.Context, id string) (*domain.AnomalyEvent, error) {
	if id == "" || id == "missing" {
		return nil, errors.New("not found")
	}
	return &domain.AnomalyEvent{ID: id, ClusterID: "host", Namespace: "vcluster-acme", Metric: "crash_loop_count", Severity: domain.SeverityCritical}, nil
}
func (f *fakeRepo) AcknowledgeEvent(ctx context.Context, id string) error { return nil }
func (f *fakeRepo) GetStats(ctx context.Context, clusterID string) (*domain.AnomalyStats, error) {
	return nil, nil
}
func (f *fakeRepo) SaveAlertRule(ctx context.Context, rule *domain.AlertRule) error { return nil }
func (f *fakeRepo) ListAlertRules(ctx context.Context, clusterID string) ([]domain.AlertRule, error) {
	return nil, nil
}
func (f *fakeRepo) GetAlertRule(ctx context.Context, id string) (*domain.AlertRule, error) {
	return nil, nil
}
func (f *fakeRepo) UpdateAlertRule(ctx context.Context, rule *domain.AlertRule) error { return nil }
func (f *fakeRepo) DeleteAlertRule(ctx context.Context, id string) error              { return nil }

func (f *fakeRepo) SaveRemediation(ctx context.Context, log *domain.RemediationLog) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remediations[log.ID] = log
	return nil
}

func (f *fakeRepo) ListRemediations(ctx context.Context, clusterID string, limit int) ([]domain.RemediationLog, error) {
	return nil, nil
}

func (f *fakeRepo) GetRemediation(ctx context.Context, id string) (*domain.RemediationLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	log, ok := f.remediations[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *log
	return &cp, nil
}

func (f *fakeRepo) UpdateRemediation(ctx context.Context, log *domain.RemediationLog) error {
	f.mu.Lock()
	f.remediations[log.ID] = log
	f.mu.Unlock()
	f.updates <- log
	return nil
}

type fakeRuns struct {
	res  ports.Handoff
	err  error
	got  *domain.AnomalyEvent
	hint domain.ActionType
}

func (r *fakeRuns) Investigate(ctx context.Context, ev *domain.AnomalyEvent, suggested domain.ActionType) (ports.Handoff, error) {
	r.got, r.hint = ev, suggested
	return r.res, r.err
}

type fakePublisher struct{ got []*domain.RemediationLog }

func (p *fakePublisher) PublishRemediation(ctx context.Context, log *domain.RemediationLog) error {
	p.got = append(p.got, log)
	return nil
}
func (p *fakePublisher) Close() {}

func event() *domain.AnomalyEvent {
	return &domain.AnomalyEvent{ID: "a1", ClusterID: "host", Namespace: "vcluster-acme", Resource: "web-1", Metric: "crash_loop_count", Severity: domain.SeverityCritical}
}

func TestRemediate_HandsOffAndRecordsRun(t *testing.T) {
	repo := newFakeRepo()
	runs := &fakeRuns{res: ports.Handoff{Status: "started", RunID: "r1", TenantID: "t1"}}
	pub := &fakePublisher{}
	svc := services.NewHealingService(repo, runs, pub)
	if err := svc.Remediate(context.Background(), event()); err != nil {
		t.Fatal(err)
	}
	final := <-repo.updates
	if final.Status != domain.RemediationHandedOff || final.RunID != "r1" || final.TenantID != "t1" || final.CompletedAt == nil {
		t.Fatalf("log %+v", final)
	}
	if runs.got.ID != "a1" || runs.hint != domain.ActionRestartPod {
		t.Fatalf("hand-off %+v hint %s", runs.got, runs.hint)
	}
	if len(pub.got) != 1 {
		t.Fatalf("published %d", len(pub.got))
	}
}

func TestRemediate_SkippedAndFailedAreNotSuccess(t *testing.T) {
	cases := []struct {
		name string
		runs ports.AgentRuns
		want domain.RemediationStatus
		note string
	}{
		{"no agent-runtime", nil, domain.RemediationSkipped, "agent-runtime is not configured"},
		{"run in progress", &fakeRuns{res: ports.Handoff{Status: "already_active", Reason: "busy"}}, domain.RemediationSkipped, "already_active: busy"},
		{"unknown owner", &fakeRuns{res: ports.Handoff{Status: "unknown_owner"}}, domain.RemediationSkipped, "unknown_owner"},
		{"agent-runtime down", &fakeRuns{err: errors.New("connection refused")}, domain.RemediationFailed, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := newFakeRepo()
			svc := services.NewHealingService(repo, c.runs, nil)
			if err := svc.Remediate(context.Background(), event()); err != nil {
				t.Fatal(err)
			}
			final := <-repo.updates
			if final.Status != c.want || final.Note != c.note || final.RunID != "" {
				t.Fatalf("log %+v", final)
			}
			if c.want == domain.RemediationFailed && final.ErrorMsg == "" {
				t.Fatal("failure without an error message")
			}
		})
	}
}

func TestRetry_HandsOffAgain(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["f1"] = &domain.RemediationLog{ID: "f1", AnomalyID: "a1", Status: domain.RemediationFailed, ActionType: domain.ActionRestartPod}
	runs := &fakeRuns{res: ports.Handoff{Status: "started", RunID: "r2"}}
	svc := services.NewHealingService(repo, runs, nil)
	got, err := svc.Retry(context.Background(), "f1")
	if err != nil || got.ID == "f1" || got.Status != domain.RemediationHandedOff || got.RunID != "r2" || got.Note != "retry of f1" {
		t.Fatalf("retry %+v %v", got, err)
	}
	if repo.remediations["f1"].Status != domain.RemediationFailed {
		t.Fatal("original changed")
	}
}

func TestRetry_Errors(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["ok"] = &domain.RemediationLog{ID: "ok", Status: domain.RemediationHandedOff}
	repo.remediations["f1"] = &domain.RemediationLog{ID: "f1", AnomalyID: "a1", Status: domain.RemediationFailed}
	repo.remediations["f2"] = &domain.RemediationLog{ID: "f2", AnomalyID: "missing", Status: domain.RemediationFailed}
	svc := services.NewHealingService(repo, &fakeRuns{}, nil)
	if _, err := svc.Retry(context.Background(), "nope"); !errors.Is(err, services.ErrRemediationNotFound) {
		t.Fatalf("not found: %v", err)
	}
	if _, err := svc.Retry(context.Background(), "ok"); !errors.Is(err, services.ErrRemediationNotRetryable) {
		t.Fatalf("not retryable: %v", err)
	}
	if _, err := svc.Retry(context.Background(), "f2"); !errors.Is(err, services.ErrRemediationNotFound) {
		t.Fatalf("missing anomaly: %v", err)
	}
	if _, err := services.NewHealingService(repo, nil, nil).Retry(context.Background(), "f1"); !errors.Is(err, services.ErrAgentRuntimeUnavailable) {
		t.Fatalf("no agent-runtime: %v", err)
	}
}
