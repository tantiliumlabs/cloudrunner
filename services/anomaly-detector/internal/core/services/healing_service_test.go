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
	return nil, nil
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

type fakeHealer struct {
	err error
}

func (h *fakeHealer) Execute(ctx context.Context, action ports.HealingAction) error {
	return h.err
}

type fakePublisher struct{}

func (p *fakePublisher) PublishRemediation(ctx context.Context, log *domain.RemediationLog) error {
	return nil
}
func (p *fakePublisher) Close() {}

func waitForUpdate(t *testing.T, updates chan *domain.RemediationLog) *domain.RemediationLog {
	t.Helper()
	select {
	case final := <-updates:
		return final
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async retry to complete")
		return nil
	}
}

func TestRetry_FailedRemediation_ExecutesAndSucceeds(t *testing.T) {
	repo := newFakeRepo()
	original := &domain.RemediationLog{
		ID:         "orig-1",
		AnomalyID:  "anomaly-1",
		ClusterID:  "cluster-1",
		ActionType: domain.ActionRestartPod,
		TargetKind: "Pod",
		TargetName: "web-abc123",
		Namespace:  "default",
		Status:     domain.RemediationFailed,
		ErrorMsg:   "pod not found",
	}
	repo.remediations[original.ID] = original

	svc := services.NewHealingService(repo, &fakeHealer{}, &fakePublisher{})

	rlog, err := svc.Retry(context.Background(), original.ID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rlog.ID == original.ID {
		t.Fatal("expected a new remediation ID, got the same as the original")
	}
	if rlog.Status != domain.RemediationExecuting {
		t.Fatalf("expected initial status executing, got %s", rlog.Status)
	}

	final := waitForUpdate(t, repo.updates)
	if final.Status != domain.RemediationSuccess {
		t.Fatalf("expected final status success, got %s", final.Status)
	}
	if final.TargetName != original.TargetName || final.ActionType != original.ActionType {
		t.Fatalf("expected retry to reuse the original target/action, got %+v", final)
	}
}

func TestRetry_HealerFails_MarksNewAttemptFailed(t *testing.T) {
	repo := newFakeRepo()
	original := &domain.RemediationLog{
		ID:         "orig-2",
		ActionType: domain.ActionCordonNode,
		TargetKind: "Node",
		TargetName: "node-1",
		Status:     domain.RemediationFailed,
	}
	repo.remediations[original.ID] = original

	svc := services.NewHealingService(repo, &fakeHealer{err: errors.New("api server unreachable")}, &fakePublisher{})

	if _, err := svc.Retry(context.Background(), original.ID); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	final := waitForUpdate(t, repo.updates)
	if final.Status != domain.RemediationFailed {
		t.Fatalf("expected final status failed, got %s", final.Status)
	}
	if final.ErrorMsg == "" {
		t.Fatal("expected error message to be set")
	}
}

func TestRetry_NotFound_ReturnsErrRemediationNotFound(t *testing.T) {
	repo := newFakeRepo()
	svc := services.NewHealingService(repo, &fakeHealer{}, &fakePublisher{})

	_, err := svc.Retry(context.Background(), "does-not-exist")
	if !errors.Is(err, services.ErrRemediationNotFound) {
		t.Fatalf("expected ErrRemediationNotFound, got %v", err)
	}
}

func TestRetry_NotFailedStatus_ReturnsErrRemediationNotRetryable(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["ok-1"] = &domain.RemediationLog{ID: "ok-1", Status: domain.RemediationSuccess}
	svc := services.NewHealingService(repo, &fakeHealer{}, &fakePublisher{})

	_, err := svc.Retry(context.Background(), "ok-1")
	if !errors.Is(err, services.ErrRemediationNotRetryable) {
		t.Fatalf("expected ErrRemediationNotRetryable, got %v", err)
	}
}

func TestRetry_NoHealerConfigured_ReturnsErrHealerUnavailable(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["orig-3"] = &domain.RemediationLog{ID: "orig-3", Status: domain.RemediationFailed}
	// A nil ports.Healer mirrors main.go's real fallback when the process
	// starts without a reachable Kubernetes cluster.
	svc := services.NewHealingService(repo, nil, &fakePublisher{})

	_, err := svc.Retry(context.Background(), "orig-3")
	if !errors.Is(err, services.ErrHealerUnavailable) {
		t.Fatalf("expected ErrHealerUnavailable, got %v", err)
	}
	repo.mu.Lock()
	n := len(repo.remediations)
	repo.mu.Unlock()
	if n != 1 {
		t.Fatalf("expected no new remediation to be saved when the healer is unavailable, have %d rows", n)
	}
}
