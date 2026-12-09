package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/services"
)

// fakeRepo implements ports.AnomalyRepository, exercising only the
// RemediationLog methods the retry endpoint touches.
type fakeRepo struct {
	mu           sync.Mutex
	remediations map[string]*domain.RemediationLog
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{remediations: map[string]*domain.RemediationLog{}}
}

func (f *fakeRepo) SaveEvent(ctx context.Context, event *domain.AnomalyEvent) error { return nil }
func (f *fakeRepo) ListEvents(ctx context.Context, clusterID, namespace, severity string, start, end time.Time, limit int) ([]domain.AnomalyEvent, error) {
	return nil, nil
}
func (f *fakeRepo) GetEvent(ctx context.Context, id string) (*domain.AnomalyEvent, error) {
	return &domain.AnomalyEvent{ID: id, Metric: "crash_loop_count", Severity: domain.SeverityCritical}, nil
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
	defer f.mu.Unlock()
	f.remediations[log.ID] = log
	return nil
}

type fakeRuns struct{ err error }

func (r *fakeRuns) Investigate(ctx context.Context, ev *domain.AnomalyEvent, suggested domain.ActionType) (ports.Handoff, error) {
	return ports.Handoff{Status: "started", RunID: "run-1"}, r.err
}

func signToken(t *testing.T, secret string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	s, err := tok.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return s
}

func newTestHandler(repo *fakeRepo, runs ports.AgentRuns) http.Handler {
	anomalySvc := services.NewAnomalyService(repo)
	healingSvc := services.NewHealingService(repo, runs, nil)
	jwtCfg := authmiddleware.NewJWTConfig("test-secret")
	return handler.New(anomalySvc, healingSvc, jwtCfg).Router()
}

func doRetry(t *testing.T, h http.Handler, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/remediations/"+id+"/retry", nil)
	req.Header.Set("Authorization", "Bearer "+signToken(t, "test-secret"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRetryRemediation_NoToken_Returns401(t *testing.T) {
	h := newTestHandler(newFakeRepo(), &fakeRuns{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/remediations/x/retry", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestRetryRemediation_UnknownID_Returns404(t *testing.T) {
	h := newTestHandler(newFakeRepo(), &fakeRuns{})
	rec := doRetry(t, h, "does-not-exist")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRetryRemediation_NotFailedStatus_Returns409(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["r1"] = &domain.RemediationLog{ID: "r1", Status: domain.RemediationSuccess}
	h := newTestHandler(repo, &fakeRuns{})

	rec := doRetry(t, h, "r1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRetryRemediation_NoAgentRuntime_Returns503(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["r2"] = &domain.RemediationLog{ID: "r2", Status: domain.RemediationFailed}
	h := newTestHandler(repo, nil)

	rec := doRetry(t, h, "r2")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRetryRemediation_Failed_Returns202WithNewLog(t *testing.T) {
	repo := newFakeRepo()
	repo.remediations["r3"] = &domain.RemediationLog{
		ID:         "r3",
		AnomalyID:  "a3",
		ActionType: domain.ActionRestartPod,
		TargetKind: "Pod",
		TargetName: "web-1",
		Namespace:  "default",
		Status:     domain.RemediationFailed,
	}
	h := newTestHandler(repo, &fakeRuns{})

	rec := doRetry(t, h, "r3")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	var body domain.RemediationLog
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.ID == "r3" {
		t.Fatal("expected a new remediation ID in the response, got the original's")
	}
	if body.Status != domain.RemediationHandedOff || body.RunID != "run-1" {
		t.Fatalf("expected a handed-off retry with its run, got %s %q", body.Status, body.RunID)
	}
}
