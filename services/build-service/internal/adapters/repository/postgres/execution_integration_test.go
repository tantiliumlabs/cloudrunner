package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// Runs against a real, disposable Postgres: TEST_DATABASE_URL=postgres://...
// Skipped otherwise.
func TestRepository_ExecutionRoundTrip(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	schema := fmt.Sprintf("build_test_%d", time.Now().UnixNano())
	if _, err := sqlDB.ExecContext(ctx, `CREATE SCHEMA `+schema+`; SET search_path = `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := sqlDB.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Logf("drop test schema %s: %v", schema, err)
		}
	}()
	_ = goose.SetDialect("postgres")
	goose.SetLogger(goose.NopLogger())
	for _, step := range []func() error{
		func() error { return goose.UpContext(ctx, sqlDB, "../../../../migrations") },
		func() error { return goose.DownToContext(ctx, sqlDB, "../../../../migrations", 4) },
		func() error { return goose.UpContext(ctx, sqlDB, "../../../../migrations") },
	} {
		if err := step(); err != nil {
			t.Fatalf("migrations: %v", err)
		}
	}

	repo := NewRepository(bun.NewDB(sqlDB, pgdialect.New()))
	if e, err := repo.GetExecution(ctx, "missing"); e != nil || err != nil {
		t.Fatalf("missing execution = %v, %v; want nil, nil", e, err)
	}

	e := &domain.PipelineExecution{
		RunID: "run-1", PipelineID: "p1", TenantID: "t1", ImageRepo: "r/tenant-t1/web", ImageTag: "abc-1",
		Spec: domain.RunSpec{Commit: "abc", Pipeline: domain.PipelineSnapshot{Name: "web", Environments: []domain.EnvironmentSpec{
			{Position: 0, Name: "dev", AppID: "a1"}, {Position: 1, Name: "prod", AppID: "a2", RequiresApproval: true},
		}}},
		RunTokenHash: "h", DeployGenerations: map[int]int64{}, Status: domain.RunQueued, CreatedAt: time.Now(),
	}
	if err := repo.CreateExecution(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	now := time.Now()
	e.WorkflowName, e.ImageDigest, e.Status, e.FinishedAt = "ci-x", "sha256:ab", domain.RunSuccess, &now
	e.DeployGenerations[1] = 7
	if err := repo.UpdateExecution(ctx, e); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := repo.GetExecution(ctx, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkflowName != "ci-x" || got.DeployGenerations[1] != 7 || got.Spec.Environment(1).AppID != "a2" ||
		got.Status != domain.RunSuccess || got.FinishedAt == nil || got.RunTokenHash != "h" {
		t.Fatalf("round trip = %+v", got)
	}
}
