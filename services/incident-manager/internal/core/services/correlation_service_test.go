package services_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// fakeRepo implements ports.Repository, exercising only what
// CorrelationService/IncidentService.Create actually touch.
type fakeRepo struct {
	mu        sync.Mutex
	incidents []*domain.Incident
	events    []*domain.IncidentEvent
}

func (f *fakeRepo) SaveIncident(ctx context.Context, inc *domain.Incident) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.incidents = append(f.incidents, inc)
	return nil
}
func (f *fakeRepo) GetIncident(ctx context.Context, id string) (*domain.Incident, error) {
	return nil, nil
}
func (f *fakeRepo) ListIncidents(ctx context.Context, clusterID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error) {
	return nil, nil
}
func (f *fakeRepo) UpdateIncident(ctx context.Context, inc *domain.Incident) error { return nil }
func (f *fakeRepo) GetMetrics(ctx context.Context, clusterID, namespace string) (*domain.IncidentMetrics, error) {
	return nil, nil
}
func (f *fakeRepo) AppendEvent(ctx context.Context, ev *domain.IncidentEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}
func (f *fakeRepo) ListEvents(ctx context.Context, incidentID string) ([]domain.IncidentEvent, error) {
	return nil, nil
}
func (f *fakeRepo) SaveRunbook(ctx context.Context, rb *domain.Runbook) error { return nil }
func (f *fakeRepo) GetRunbook(ctx context.Context, id string) (*domain.Runbook, error) {
	return nil, nil
}
func (f *fakeRepo) ListRunbooks(ctx context.Context, clusterID string) ([]domain.Runbook, error) {
	return nil, nil
}
func (f *fakeRepo) UpdateRunbook(ctx context.Context, rb *domain.Runbook) error { return nil }
func (f *fakeRepo) DeleteRunbook(ctx context.Context, id string) error          { return nil }
func (f *fakeRepo) SaveExecution(ctx context.Context, exec *domain.RunbookExecution) error {
	return nil
}
func (f *fakeRepo) UpdateExecution(ctx context.Context, exec *domain.RunbookExecution) error {
	return nil
}
func (f *fakeRepo) GetExecution(ctx context.Context, id string) (*domain.RunbookExecution, error) {
	return nil, nil
}
func (f *fakeRepo) ListExecutions(ctx context.Context, incidentID string) ([]domain.RunbookExecution, error) {
	return nil, nil
}
func (f *fakeRepo) SavePIR(ctx context.Context, pir *domain.PostIncidentReport) error { return nil }
func (f *fakeRepo) GetPIR(ctx context.Context, incidentID string) (*domain.PostIncidentReport, error) {
	return nil, nil
}

func newCorrelationServiceForTest() (*services.CorrelationService, *fakeRepo) {
	repo := &fakeRepo{}
	incidentSvc := services.NewIncidentService(repo, nil)
	return services.NewCorrelationService(incidentSvc, repo), repo
}

func TestProcessSecurityPosture_CleanSnapshot_NoIncidentCreated(t *testing.T) {
	cs, repo := newCorrelationServiceForTest()

	err := cs.ProcessSecurityPosture(context.Background(), "cluster-1", 0, 0, 0, 95)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if len(repo.incidents) != 0 {
		t.Fatalf("expected no incident for a clean posture snapshot, got %d", len(repo.incidents))
	}
}

func TestProcessSecurityPosture_CriticalVulns_CreatesCriticalIncident(t *testing.T) {
	cs, repo := newCorrelationServiceForTest()

	err := cs.ProcessSecurityPosture(context.Background(), "cluster-1", 2, 1, 0, 40)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if len(repo.incidents) != 1 {
		t.Fatalf("expected 1 incident, got %d", len(repo.incidents))
	}
	inc := repo.incidents[0]
	if inc.Category != domain.CategorySecurity {
		t.Fatalf("expected category security, got %s", inc.Category)
	}
	if inc.Severity != domain.SeverityCritical {
		t.Fatalf("expected severity critical, got %s", inc.Severity)
	}
	if inc.ClusterID != "cluster-1" {
		t.Fatalf("expected cluster-1, got %s", inc.ClusterID)
	}
}

func TestProcessSecurityPosture_FailingCompliance_CreatesIncident(t *testing.T) {
	cs, repo := newCorrelationServiceForTest()

	err := cs.ProcessSecurityPosture(context.Background(), "cluster-1", 0, 0, 5, 60)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if len(repo.incidents) != 1 {
		t.Fatalf("expected 1 incident for failing compliance, got %d", len(repo.incidents))
	}
	if repo.incidents[0].Severity != domain.SeverityHigh {
		t.Fatalf("expected severity high for >3 failing checks, got %s", repo.incidents[0].Severity)
	}
}

func TestProcessSecurityPosture_SecondSnapshotWithinWindow_AppendsNotDuplicates(t *testing.T) {
	cs, repo := newCorrelationServiceForTest()

	if err := cs.ProcessSecurityPosture(context.Background(), "cluster-1", 1, 0, 0, 50); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := cs.ProcessSecurityPosture(context.Background(), "cluster-1", 1, 0, 0, 48); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if len(repo.incidents) != 1 {
		t.Fatalf("expected exactly 1 incident across two snapshots within the correlation window, got %d", len(repo.incidents))
	}
	if len(repo.events) < 1 {
		t.Fatal("expected the second snapshot to append a correlated event")
	}
}

func TestProcessAnomaly_ClusterWideMetric_NamesTheCluster(t *testing.T) {
	repo := &fakeRepo{}
	svc := services.NewCorrelationService(services.NewIncidentService(repo, nil), repo)

	if err := svc.ProcessAnomaly(context.Background(), "c1", "crash_loop_count", "", "", domain.SeverityHigh); err != nil {
		t.Fatal(err)
	}
	if len(repo.incidents) != 1 {
		t.Fatalf("incidents = %d, want 1", len(repo.incidents))
	}
	inc := repo.incidents[0]
	if inc.Title != "crash_loop_count anomaly detected in the cluster" {
		t.Errorf("title = %q", inc.Title)
	}
	if strings.Contains(inc.Description, " /") {
		t.Errorf("description has an empty resource: %q", inc.Description)
	}
}

func TestProcessAnomaly_RepeatStaysOneIncident(t *testing.T) {
	repo := &fakeRepo{}
	svc := services.NewCorrelationService(services.NewIncidentService(repo, nil), repo)

	for i := 0; i < 3; i++ {
		if err := svc.ProcessAnomaly(context.Background(), "c1", "crash_loop_count", "", "", domain.SeverityHigh); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.incidents) != 1 {
		t.Errorf("incidents = %d, want 1", len(repo.incidents))
	}
	if len(repo.events) < 2 {
		t.Errorf("events = %d, want the repeats recorded", len(repo.events))
	}
}
