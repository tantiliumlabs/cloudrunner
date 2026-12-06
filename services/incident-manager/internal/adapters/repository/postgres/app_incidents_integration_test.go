package postgres

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

// Runs against a migrated database: INCIDENT_MANAGER_TEST_DATABASE_URL,
// with search_path=incidents.
func TestAppIncidentQueries(t *testing.T) {
	dsn := os.Getenv("INCIDENT_MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("INCIDENT_MANAGER_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn))), pgdialect.New())
	defer func() { _ = db.Close() }()
	repo := New(db)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM incidents.incidents WHERE app_id = 'it-app'")
		_, _ = db.ExecContext(ctx, "DELETE FROM incidents.app_changes WHERE app_id = 'it-app'")
	})

	at := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	if inc, err := repo.FindOpenAppIncident(ctx, "it-app"); err != nil || inc != nil {
		t.Fatalf("want no open incident, got %+v, %v", inc, err)
	}
	resolved := &domain.Incident{ID: "it-1", ClusterID: "", Title: "old", Severity: "high", Status: domain.StatusResolved,
		Category: domain.CategoryPodCrash, SourceEventIDs: []string{}, CreatedAt: at.Add(-time.Hour), AppID: "it-app",
		SummaryEvidence: []domain.Evidence{}}
	open := &domain.Incident{ID: "it-2", Title: "mpayer keeps crashing", Severity: "high", Status: domain.StatusOpen,
		Category: domain.CategoryPodCrash, SourceEventIDs: []string{"sig-1"}, CreatedAt: at, AppID: "it-app",
		TenantID: "tenant-a", Namespace: "vcluster-acme",
		SummaryEvidence: []domain.Evidence{{Kind: "instance", Label: "restarted 5 times", Ref: "pod/default/x"}}}
	for _, inc := range []*domain.Incident{resolved, open} {
		if err := repo.SaveIncident(ctx, inc); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repo.FindOpenAppIncident(ctx, "it-app")
	if err != nil || got == nil || got.ID != "it-2" || len(got.SummaryEvidence) != 1 || got.SummaryEvidence[0].Ref != "pod/default/x" {
		t.Fatalf("want the open incident with its evidence, got %+v, %v", got, err)
	}
	list, err := repo.ListAppIncidents(ctx, "it-app", "vcluster-acme", "", 10)
	if err != nil || len(list) != 1 || list[0].ID != "it-2" {
		t.Fatalf("namespace should narrow the list: %+v, %v", list, err)
	}

	c := &domain.AppChange{EventID: "it-evt", AppID: "it-app", Kind: "update", Version: "v2", OccurredAt: at.Add(-10 * time.Minute)}
	if ok, err := repo.SaveAppChange(ctx, c); err != nil || !ok {
		t.Fatalf("first save: %v %v", ok, err)
	}
	if ok, err := repo.SaveAppChange(ctx, c); err != nil || ok {
		t.Fatalf("second save should be a no-op: %v %v", ok, err)
	}
	changes, err := repo.ListAppChanges(ctx, "it-app", at.Add(-30*time.Minute), at)
	if err != nil || len(changes) != 1 || changes[0].Version != "v2" {
		t.Fatalf("changes: %+v, %v", changes, err)
	}
	if changes, _ := repo.ListAppChanges(ctx, "it-app", at.Add(-5*time.Minute), at); len(changes) != 0 {
		t.Fatalf("window should exclude older changes: %+v", changes)
	}
}
