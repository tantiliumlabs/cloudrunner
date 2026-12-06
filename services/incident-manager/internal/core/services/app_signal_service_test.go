package services_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// fakeAppRepo is fakeRepo plus the app incident queries, answering from
// the incidents fakeRepo has saved.
type fakeAppRepo struct {
	*fakeRepo
	changes []domain.AppChange
	updated []*domain.Incident
}

func (f *fakeAppRepo) FindOpenAppIncident(_ context.Context, appID string) (*domain.Incident, error) {
	for i := len(f.incidents) - 1; i >= 0; i-- {
		if inc := f.incidents[i]; inc.AppID == appID && inc.Status != domain.StatusResolved {
			return inc, nil
		}
	}
	return nil, nil
}

func (f *fakeAppRepo) GetIncident(_ context.Context, id string) (*domain.Incident, error) {
	for _, inc := range f.incidents {
		if inc.ID == id {
			return inc, nil
		}
	}
	return nil, nil
}

func (f *fakeAppRepo) ListAppIncidents(context.Context, string, string, domain.IncidentStatus, int) ([]domain.Incident, error) {
	return nil, nil
}

func (f *fakeAppRepo) SaveAppChange(_ context.Context, c *domain.AppChange) (bool, error) {
	for _, existing := range f.changes {
		if existing.EventID == c.EventID {
			return false, nil
		}
	}
	f.changes = append(f.changes, *c)
	return true, nil
}

func (f *fakeAppRepo) ListAppChanges(_ context.Context, appID string, since, until time.Time) ([]domain.AppChange, error) {
	var out []domain.AppChange
	for _, c := range f.changes {
		if c.AppID == appID && !c.OccurredAt.Before(since) && !c.OccurredAt.After(until) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeAppRepo) UpdateIncident(_ context.Context, inc *domain.Incident) error {
	f.updated = append(f.updated, inc)
	return nil
}

func newAppSignalServiceForTest() (*services.AppSignalService, *fakeAppRepo) {
	repo := &fakeAppRepo{fakeRepo: &fakeRepo{}}
	incidentSvc := services.NewIncidentService(repo, nil)
	return services.NewAppSignalService(incidentSvc, repo, repo), repo
}

var signalAt = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

func crashSignal(id, severity string) services.AppSignal {
	return services.AppSignal{
		SignalID: id, Kind: "crash_loop", Severity: severity, TenantID: "tenant-a", CloudSpaceID: "cs-1",
		AppID: "app-1", AppName: "mpayer", Namespace: "vcluster-acme",
		Summary:    "mpayer keeps crashing: it restarted 5 times, last exit code 1.",
		Evidence:   []domain.Evidence{{Kind: "instance", Label: "mpayer-1 restarted 5 times", Ref: "pod/default/mpayer-1"}},
		DetectedAt: signalAt,
	}
}

func eventsOfType(repo *fakeAppRepo, t string) []*domain.IncidentEvent {
	var out []*domain.IncidentEvent
	for _, e := range repo.events {
		if e.EventType == t {
			out = append(out, e)
		}
	}
	return out
}

func TestAppSignalOpensAnIncidentLinkedToTheApp(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	if err := svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high")); err != nil {
		t.Fatal(err)
	}
	if len(repo.incidents) != 1 {
		t.Fatalf("want 1 incident, got %d", len(repo.incidents))
	}
	inc := repo.incidents[0]
	if inc.AppID != "app-1" || inc.TenantID != "tenant-a" || inc.CloudSpaceID != "cs-1" || inc.Namespace != "vcluster-acme" ||
		inc.Title != "mpayer keeps crashing" || inc.Severity != domain.SeverityHigh || !inc.CreatedAt.Equal(signalAt) {
		t.Fatalf("unexpected incident: %+v", inc)
	}
	if len(inc.SummaryEvidence) != 1 || inc.SummaryEvidence[0].Ref != "pod/default/mpayer-1" {
		t.Fatalf("summary evidence: %+v", inc.SummaryEvidence)
	}
	if len(eventsOfType(repo, "created")) != 1 || len(eventsOfType(repo, "signal")) != 1 {
		t.Fatalf("want created + signal events, got %+v", repo.events)
	}
}

func TestLaterSignalsJoinTheOpenIncidentAndRaiseSeverity(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	oom := crashSignal("sig-2", "critical")
	oom.Kind = "oom_killed"
	if err := svc.ProcessSignal(context.Background(), oom); err != nil {
		t.Fatal(err)
	}
	if len(repo.incidents) != 1 {
		t.Fatalf("a second signal must not open a second incident, got %d", len(repo.incidents))
	}
	if len(repo.updated) != 1 || repo.updated[0].Severity != domain.SeverityCritical {
		t.Fatalf("severity should rise to critical: %+v", repo.updated)
	}
	if len(eventsOfType(repo, "signal")) != 2 {
		t.Fatalf("want 2 signal events, got %d", len(eventsOfType(repo, "signal")))
	}
}

func TestRecoveryIsRecordedButDoesNotResolve(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	rec := crashSignal("sig-2", "")
	rec.Kind, rec.Summary = "recovered", "mpayer is healthy again."
	if err := svc.ProcessSignal(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if repo.incidents[0].Status != domain.StatusOpen {
		t.Fatalf("recovery must not resolve the incident, status=%s", repo.incidents[0].Status)
	}
	signals := eventsOfType(repo, "signal")
	if len(signals) != 2 || signals[1].Metadata["kind"] != "recovered" {
		t.Fatalf("want a recovered signal event: %+v", signals)
	}
}

func TestRecoveryWithoutAnIncidentIsIgnored(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	rec := crashSignal("sig-1", "")
	rec.Kind = "recovered"
	if err := svc.ProcessSignal(context.Background(), rec); err != nil || len(repo.incidents) != 0 || len(repo.events) != 0 {
		t.Fatalf("err=%v incidents=%d events=%d", err, len(repo.incidents), len(repo.events))
	}
}

func TestRecentChangesAreAddedToANewIncident(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	old := domain.AppChange{EventID: "evt-old", AppID: "app-1", AppName: "mpayer", Kind: "update", Version: "v1", OccurredAt: signalAt.Add(-2 * time.Hour)}
	recent := domain.AppChange{EventID: "evt-new", AppID: "app-1", AppName: "mpayer", Kind: "update", Version: "v2",
		ActorEmail: "maya@acme.test", OccurredAt: signalAt.Add(-10 * time.Minute)}
	other := domain.AppChange{EventID: "evt-other", AppID: "app-2", AppName: "web", Kind: "update", OccurredAt: signalAt.Add(-5 * time.Minute)}
	for _, c := range []domain.AppChange{old, recent, other} {
		if err := svc.ProcessDeploy(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.events) != 0 {
		t.Fatal("changes without an open incident only get stored")
	}

	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	changes := eventsOfType(repo, "change")
	if len(changes) != 1 {
		t.Fatalf("want only the change from the last 30 minutes, got %+v", changes)
	}
	c := changes[0]
	if c.Message != "mpayer was updated to v2 by maya@acme.test" || c.Author != "maya@acme.test" ||
		!c.OccurredAt.Equal(recent.OccurredAt) || c.Metadata["deploy_event_id"] != "evt-new" {
		t.Fatalf("unexpected change event: %+v", c)
	}
}

func TestDeployDuringAnIncidentJoinsItsTimelineOnce(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	rollback := domain.AppChange{EventID: "evt-rb", AppID: "app-1", AppName: "mpayer", Kind: "rollback", Version: "v1", OccurredAt: signalAt.Add(5 * time.Minute)}
	_ = svc.ProcessDeploy(context.Background(), rollback)
	_ = svc.ProcessDeploy(context.Background(), rollback) // redelivered
	changes := eventsOfType(repo, "change")
	if len(changes) != 1 || !strings.Contains(changes[0].Message, "rolled back to v1") {
		t.Fatalf("want one rollback change event, got %+v", changes)
	}
}

func TestDeletingAnAppResolvesItsIncident(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	del := domain.AppChange{EventID: "evt-del", AppID: "app-1", AppName: "mpayer", Kind: "delete", Version: "v9", ActorEmail: "maya@acme.test", OccurredAt: signalAt.Add(time.Minute)}
	if err := svc.ProcessDeploy(context.Background(), del); err != nil {
		t.Fatal(err)
	}
	if repo.incidents[0].Status != domain.StatusResolved || repo.incidents[0].ResolvedAt == nil {
		t.Fatalf("still open: %+v", repo.incidents[0])
	}
	changes := eventsOfType(repo, "change")
	if len(changes) != 1 || changes[0].Message != "mpayer was deleted by maya@acme.test" {
		t.Fatalf("change events: %+v", changes)
	}
	if resolved := eventsOfType(repo, "resolved"); len(resolved) != 1 || !strings.Contains(resolved[0].Message, "maya@acme.test") {
		t.Fatalf("resolved events: %+v", resolved)
	}

	// Redelivered: nothing left to do, and nothing repeated.
	if err := svc.ProcessDeploy(context.Background(), del); err != nil {
		t.Fatal(err)
	}
	if len(eventsOfType(repo, "change")) != 1 || len(eventsOfType(repo, "resolved")) != 1 {
		t.Fatalf("repeated on redelivery: %+v", repo.events)
	}
}

func TestDeletingAnAppLeavesOtherAppsIncidentsOpen(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	_ = svc.ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	del := domain.AppChange{EventID: "evt-del", AppID: "app-2", AppName: "other", Kind: "delete", OccurredAt: signalAt}
	if err := svc.ProcessDeploy(context.Background(), del); err != nil {
		t.Fatal(err)
	}
	if repo.incidents[0].Status != domain.StatusOpen {
		t.Fatalf("resolved another app's incident: %+v", repo.incidents[0])
	}
}

func TestSignalsWithoutAnAppAreIgnored(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	sig := crashSignal("sig-1", "high")
	sig.AppID = ""
	if err := svc.ProcessSignal(context.Background(), sig); err != nil || len(repo.incidents) != 0 {
		t.Fatalf("err=%v incidents=%d", err, len(repo.incidents))
	}
}

func TestSLOBurnOpensAPerformanceIncident(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	sig := crashSignal("sig-slo", "critical")
	sig.Kind = "slo_burn"
	sig.Evidence = []domain.Evidence{{Kind: "slo", Label: "99.5% of requests succeed over 30 days", Ref: "slo/s1"}}
	if err := svc.ProcessSignal(context.Background(), sig); err != nil {
		t.Fatal(err)
	}
	inc := repo.incidents[0]
	if inc.Title != "mpayer is using its error budget too fast" || inc.Category != domain.CategoryPerformance || inc.Severity != domain.SeverityCritical {
		t.Fatalf("unexpected incident: %+v", inc)
	}
}
