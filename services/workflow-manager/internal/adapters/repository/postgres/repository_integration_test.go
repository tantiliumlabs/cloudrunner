package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// Runs against a real, disposable Postgres: TEST_DATABASE_URL=postgres://...
// Skipped otherwise.
func openTestDB(t *testing.T) *bun.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("wm_test_%d", time.Now().UnixNano())
	admin := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithConnParams(map[string]interface{}{"search_path": schema})))
	t.Cleanup(func() { sqlDB.Close() })

	_ = goose.SetDialect("postgres")
	goose.SetLogger(goose.NopLogger())
	for _, step := range []func() error{
		func() error { return goose.UpContext(ctx, sqlDB, "../../../../migrations") },
		func() error { return goose.DownToContext(ctx, sqlDB, "../../../../migrations", 0) },
		func() error { return goose.UpContext(ctx, sqlDB, "../../../../migrations") },
	} {
		if err := step(); err != nil {
			t.Fatalf("migrations: %v", err)
		}
	}
	return bun.NewDB(sqlDB, pgdialect.New())
}

func ptr(s string) *string { return &s }

func TestRepository_RunsScopeAndNotify(t *testing.T) {
	db := openTestDB(t)
	repo := NewRepository(db)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events := make(chan domain.RunEvent, 16)
	refreshed := make(chan struct{}, 1)
	go Listen(ctx, db, func(ev domain.RunEvent) { events <- ev }, func() { refreshed <- struct{}{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	time.Sleep(300 * time.Millisecond) // let LISTEN register

	start := time.Now().Add(-time.Hour)
	runs := []*domain.WorkflowRecord{
		{ClusterID: "host", Namespace: "kubeopera-data-a", Name: "wf-a", UID: "1", TenantID: ptr("tenant-a"), Source: domain.SourceDataPipeline,
			Phase: domain.PhaseRunning, StartedAt: &start, DAGSnapshot: []domain.DAGNode{{ID: "n1", DisplayName: "extract", Phase: "Running"}}},
		{ClusterID: "host", Namespace: "kubeopera-data-b", Name: "wf-b", UID: "2", TenantID: ptr("tenant-b"), Source: domain.SourceDataPipeline,
			Phase: domain.PhaseFailed, StartedAt: &start},
		{ClusterID: "gke", Region: "us-central1", Provider: "gcp", Namespace: "etl", Name: "wf-g", UID: "3", Source: domain.SourceExternal,
			Phase: domain.PhaseSucceeded, StartedAt: &start},
	}
	for _, r := range runs {
		if err := repo.UpsertRun(ctx, r); err != nil {
			t.Fatalf("upsert %s: %v", r.Name, err)
		}
	}
	// Second write of the same Workflow updates in place.
	finished := time.Now()
	runs[0].Phase, runs[0].FinishedAt = domain.PhaseFailed, &finished
	firstID := runs[0].ID
	if err := repo.UpsertRun(ctx, runs[0]); err != nil {
		t.Fatal(err)
	}
	if runs[0].ID != firstID {
		t.Fatalf("upsert changed the row id: %s → %s", firstID, runs[0].ID)
	}

	got, err := repo.GetRun(ctx, "host", "kubeopera-data-a", "wf-a")
	if err != nil || got == nil || got.Phase != domain.PhaseFailed || len(got.DAGSnapshot) != 1 || got.DAGSnapshot[0].DisplayName != "extract" {
		t.Fatalf("GetRun = %+v, %v", got, err)
	}
	if missing, err := repo.GetRun(ctx, "host", "x", "y"); missing != nil || err != nil {
		t.Fatalf("missing run = %v, %v", missing, err)
	}

	list := func(s domain.Scope, f domain.RunFilter) []string {
		t.Helper()
		f.Page, f.Limit = 1, 50
		rows, total, err := repo.ListRuns(ctx, s, f)
		if err != nil {
			t.Fatal(err)
		}
		if total != len(rows) {
			t.Fatalf("total %d vs %d rows", total, len(rows))
		}
		var names []string
		for _, r := range rows {
			if r.DAGSnapshot != nil {
				t.Fatal("the list must not carry DAG snapshots")
			}
			names = append(names, r.Name)
		}
		return names
	}
	tenantA := domain.Scope{TenantID: "tenant-a"}
	if names := list(tenantA, domain.RunFilter{}); len(names) != 1 || names[0] != "wf-a" {
		t.Fatalf("tenant-a sees %v", names)
	}
	withGrant := tenantA.WithGrants([]domain.AccessGrant{{TenantID: "tenant-a", ClusterID: "gke", Namespace: "etl"}})
	if names := list(withGrant, domain.RunFilter{}); len(names) != 2 {
		t.Fatalf("tenant-a with grant sees %v", names)
	}
	if names := list(withGrant, domain.RunFilter{Provider: "gcp"}); len(names) != 1 || names[0] != "wf-g" {
		t.Fatalf("grant + provider filter sees %v", names)
	}
	if names := list(domain.Scope{Admin: true}, domain.RunFilter{Phases: []string{domain.PhaseFailed}}); len(names) != 2 {
		t.Fatalf("admin failed filter sees %v", names)
	}
	if names := list(domain.Scope{Admin: true}, domain.RunFilter{Query: "wf-%"}); len(names) != 0 {
		t.Fatalf("LIKE wildcards must be escaped, got %v", names)
	}

	sum, err := repo.Summary(ctx, domain.Scope{Admin: true}, domain.RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Total != 3 || sum.Failed != 2 || sum.Succeeded != 1 || sum.Failed24h != 2 || sum.ByCluster["gke"] != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if s, _ := repo.Summary(ctx, tenantA, domain.RunFilter{}); s.Total != 1 || s.Failed24h != 1 {
		t.Fatalf("tenant summary = %+v", s)
	}

	if err := repo.MarkRunDeleted(ctx, "host", "kubeopera-data-b", "wf-b", "2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.PruneRuns(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v (only Workflows gone from their cluster are pruned)", n, err)
	}

	if err := RequestRefresh(ctx, db); err != nil {
		t.Fatal(err)
	}
	select {
	case <-refreshed:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh request not delivered")
	}

	// The host gets registered: its provisional id's history moves over.
	if err := repo.RenameCluster(ctx, "host", "registered-host"); err != nil {
		t.Fatal(err)
	}
	if moved, _ := repo.GetRun(ctx, "registered-host", "kubeopera-data-a", "wf-a"); moved == nil {
		t.Fatal("run not moved to the registered host id")
	}
	if old, _ := repo.GetRun(ctx, "host", "kubeopera-data-a", "wf-a"); old != nil {
		t.Fatal("run still under the provisional host id")
	}

	// Every upsert and the delete NOTIFY'd.
	seen := map[string]int{}
	timeout := time.After(5 * time.Second)
	for len(seen) < 3 || seen["wf-b"] < 2 {
		select {
		case ev := <-events:
			seen[ev.Name]++
		case <-timeout:
			t.Fatalf("notifications seen: %v", seen)
		}
	}
}

func TestRepository_PipelinesVersionsSecretsGrants(t *testing.T) {
	db := openTestDB(t)
	repo := NewRepository(db)
	ctx := context.Background()

	spec := &domain.PipelineSpec{Steps: []domain.Step{{Name: "extract", Image: "x:1"}}}
	p := &domain.DataPipeline{ID: "0b3f6c6e-6a7d-4c55-9c6d-2b3f3b0f9a11", TenantID: "tenant-a", Name: "etl", Mode: domain.ModeForm,
		Namespace: "kubeopera-data-tenant-a", CurrentVersion: 1, ConcurrencyPolicy: "Forbid"}
	v1 := &domain.DataPipelineVersion{Version: 1, Mode: domain.ModeForm, Spec: spec, RenderedYAML: "a: 1", TemplateName: "dp-etl-v1"}
	if err := repo.CreatePipeline(ctx, p, v1); err != nil {
		t.Fatal(err)
	}
	dup := *p
	dup.ID = "1b3f6c6e-6a7d-4c55-9c6d-2b3f3b0f9a11"
	if err := repo.CreatePipeline(ctx, &dup, &domain.DataPipelineVersion{Version: 1, Mode: "form", RenderedYAML: "x", TemplateName: "y"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate name: got %v, want conflict", err)
	}

	p.CurrentVersion, p.Schedule = 2, "0 2 * * *"
	v2 := &domain.DataPipelineVersion{Version: 2, Mode: domain.ModeYAML, RenderedYAML: "b: 2", TemplateName: "dp-etl-v2"}
	if err := repo.UpdatePipeline(ctx, p, v2); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdatePipeline(ctx, p, &domain.DataPipelineVersion{Version: 2, Mode: "yaml", RenderedYAML: "c", TemplateName: "z"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("concurrent version: got %v, want conflict", err)
	}

	if got, _ := repo.GetPipeline(ctx, "tenant-b", p.ID); got != nil {
		t.Fatal("another tenant read the pipeline")
	}
	if got, _ := repo.GetPipeline(ctx, "tenant-a", "not-a-uuid"); got != nil {
		t.Fatal("bad id should be not found")
	}
	got, err := repo.GetPipeline(ctx, "", p.ID)
	if err != nil || got == nil || got.CurrentVersion != 2 || got.Schedule != "0 2 * * *" {
		t.Fatalf("admin get = %+v, %v", got, err)
	}
	versions, err := repo.ListVersions(ctx, p.ID)
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[1].Spec == nil || versions[1].Spec.Steps[0].Name != "extract" {
		t.Fatalf("versions = %+v, %v", versions, err)
	}

	sec := &domain.DataSecret{TenantID: "tenant-a", Name: "warehouse", Keys: []string{"PASSWORD"}}
	if err := repo.UpsertSecret(ctx, sec); err != nil {
		t.Fatal(err)
	}
	sec.Keys = []string{"PASSWORD", "USER"}
	if err := repo.UpsertSecret(ctx, sec); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.ListSecrets(ctx, "tenant-a"); len(list) != 1 || len(list[0].Keys) != 2 {
		t.Fatalf("secrets = %+v", list)
	}

	g := &domain.AccessGrant{TenantID: "tenant-a", ClusterID: "gke", Namespace: "etl", GrantedBy: "admin@x"}
	if err := repo.CreateGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateGrant(ctx, &domain.AccessGrant{TenantID: "tenant-a", ClusterID: "gke", Namespace: "etl"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate grant: got %v", err)
	}
	if err := repo.DeleteGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}

	// Pipeline integrations round-trip, and Git status updates in place.
	p.Source = domain.SourceGit
	p.Git = &domain.GitSource{Provider: "github", Repository: "acme/etl", Branch: "main", Path: "p.yaml"}
	p.Triggers = []domain.EventTrigger{{Name: "hook", Type: domain.TriggerWebhook}}
	p.Notifications = []domain.NotificationRule{{Type: domain.NotifySlack, Secret: "slack", On: []string{"failed"}}}
	if err := repo.UpdatePipeline(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetGitStatus(ctx, p.ID, &domain.GitSyncStatus{Commit: "abc", Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	gitPipelines, err := repo.ListGitPipelines(ctx)
	if err != nil || len(gitPipelines) != 1 {
		t.Fatalf("git pipelines = %v, %v", gitPipelines, err)
	}
	gp := gitPipelines[0]
	if gp.Git.Repository != "acme/etl" || gp.GitStatus.Error != "boom" || gp.Triggers[0].Name != "hook" || gp.Notifications[0].On[0] != "failed" {
		t.Fatalf("round trip = %+v", gp)
	}

	// Each (run, channel) notification is claimed once.
	if ok, err := repo.ClaimNotification(ctx, "run-uid", "slack:slack"); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if ok, _ := repo.ClaimNotification(ctx, "run-uid", "slack:slack"); ok {
		t.Fatal("second claim succeeded")
	}
	if err := repo.FinishNotification(ctx, "run-uid", "slack:slack", "ok", "sent"); err != nil {
		t.Fatal(err)
	}

	if err := repo.DeletePipeline(ctx, "tenant-a", p.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ := repo.GetVersion(ctx, p.ID, 1); v != nil {
		t.Fatal("versions should cascade with the pipeline")
	}
}
