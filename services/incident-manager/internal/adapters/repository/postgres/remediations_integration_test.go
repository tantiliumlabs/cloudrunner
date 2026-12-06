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

// Runs against a migrated database, like TestAppIncidentQueries.
func TestRemediationQueries(t *testing.T) {
	dsn := os.Getenv("INCIDENT_MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("INCIDENT_MANAGER_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn))), pgdialect.New())
	defer func() { _ = db.Close() }()
	repo := New(db)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM incidents.remediations WHERE incident_id = 'it-inc'") })

	at := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	rm := &domain.Remediation{ID: "it-rm-1", IncidentID: "it-inc", AppID: "it-app", Kind: domain.RemediationRollback,
		Status: domain.RemediationProposed, Title: "Roll back", TargetRevision: 3, ProposedAt: at,
		BlastRadius: domain.BlastRadius{AppsAffected: []string{"mpayer"}, Migrations: "unknown",
			ChangesUndone: []domain.ChangeRef{{Kind: "update", Version: "v2", OccurredAt: at}}},
		Evidence: []domain.Evidence{{Kind: "change", Label: "v2", Ref: "change/d-1"}}, Checks: []domain.VerificationCheck{}}
	if ok, err := repo.SaveRemediation(ctx, rm); err != nil || !ok {
		t.Fatalf("save: %v %v", ok, err)
	}
	dup := *rm
	dup.ID = "it-rm-2"
	if ok, err := repo.SaveRemediation(ctx, &dup); err != nil || ok {
		t.Fatalf("second rollback for one incident: %v %v", ok, err)
	}
	mem := *rm
	mem.ID, mem.Kind, mem.Rank = "it-rm-3", domain.RemediationRaiseMemory, 1
	if ok, err := repo.SaveRemediation(ctx, &mem); err != nil || !ok {
		t.Fatalf("memory fix: %v %v", ok, err)
	}

	rm.Status = domain.RemediationVerifying
	rm.AppliedAt = &at
	rm.Checks = append(rm.Checks, domain.VerificationCheck{At: at, Healthy: true, RolledOut: true, Ready: 2, Desired: 2})
	if ok, err := repo.UpdateRemediation(ctx, rm, domain.RemediationProposed); err != nil || !ok {
		t.Fatalf("update from proposed: %v %v", ok, err)
	}
	if ok, err := repo.UpdateRemediation(ctx, rm, domain.RemediationProposed); err != nil || ok {
		t.Fatalf("stale update went through: %v %v", ok, err)
	}

	got, err := repo.GetRemediation(ctx, "it-rm-1")
	if err != nil || got.Status != domain.RemediationVerifying || len(got.Checks) != 1 || !got.Checks[0].RolledOut ||
		got.BlastRadius.ChangesUndone[0].Version != "v2" || got.Evidence[0].Ref != "change/d-1" || got.AppliedAt == nil {
		t.Fatalf("get = %+v, %v", got, err)
	}
	list, err := repo.ListRemediations(ctx, "it-inc")
	if err != nil || len(list) != 2 || list[0].ID != "it-rm-1" || list[1].ID != "it-rm-3" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	verifying, err := repo.ListRemediationsByStatus(ctx, domain.RemediationVerifying)
	if err != nil || len(verifying) != 1 || verifying[0].ID != "it-rm-1" {
		t.Fatalf("verifying = %+v, %v", verifying, err)
	}
}
