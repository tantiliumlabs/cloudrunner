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

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// Runs against a real, disposable Postgres: TEST_DATABASE_URL=postgres://...
// go test ./internal/adapters/repository/postgres/. Skipped otherwise.
func testDB(t *testing.T) *bun.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	t.Cleanup(func() { sqlDB.Close() })
	ctx := context.Background()
	schema := fmt.Sprintf("cicd_test_%d", time.Now().UnixNano())
	if _, err := sqlDB.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = sqlDB.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) })
	if _, err := sqlDB.ExecContext(ctx, `SET search_path = `+schema); err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1) // keep the search_path on the one connection
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.UpContext(ctx, sqlDB, "../../../../migrations"); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	if err := goose.DownToContext(ctx, sqlDB, "../../../../migrations", 3); err != nil {
		t.Fatalf("migrate 00004 down: %v", err)
	}
	if err := goose.UpContext(ctx, sqlDB, "../../../../migrations"); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	return bun.NewDB(sqlDB, pgdialect.New())
}

func TestRepository_ArgoPipelineLifecycle(t *testing.T) {
	db := testDB(t)
	repo := NewRepository(db)
	ctx := context.Background()

	p := &domain.Pipeline{Paths: []string{},
		TenantID: "t1", ClusterID: "default", Name: "web", Repository: "acme/web", Branch: "main",
		Provider: domain.ProviderGitHub, TriggerEvents: []string{"push"}, Engine: domain.EngineArgo,
		Branches: []string{"main"}, DockerfilePath: "Dockerfile", ScanSeverity: "CRITICAL,HIGH",
		WebhookSecretEnc: []byte{1, 2, 3},
		BuildArgs:        map[string]string{"SITE_URL": "https://example.com"}, TagSuffix: "prod",
		Environments: []domain.PipelineEnvironment{
			{Name: "dev", CloudSpaceID: "cs", AppID: "a1"},
			{Name: "prod", CloudSpaceID: "cs", AppID: "a2", RequiresApproval: true, ApproverUserIDs: []string{"u1"}, ApprovalTimeoutHours: 1},
		},
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := repo.CreatePipeline(ctx, p); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := repo.GetPipeline(ctx, "t1", p.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got.Environments) != 2 || got.Environments[1].Name != "prod" || got.Environments[1].Position != 1 ||
		got.Environments[1].ApproverUserIDs[0] != "u1" || string(got.WebhookSecretEnc) != string([]byte{1, 2, 3}) {
		t.Fatalf("round trip = %+v", got)
	}
	if got.TagSuffix != "prod" || got.BuildArgs["SITE_URL"] != "https://example.com" {
		t.Fatalf("build settings = %q %v", got.TagSuffix, got.BuildArgs)
	}
	if _, err := repo.GetPipeline(ctx, "t2", p.ID); err == nil {
		t.Fatal("another tenant read the pipeline")
	}

	// Update must not wipe the sealed webhook secret.
	got.Name = "web-2"
	if err := repo.UpdatePipeline(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := repo.ReplaceEnvironments(ctx, p.ID, []domain.PipelineEnvironment{{Name: "prod", CloudSpaceID: "cs", AppID: "a2", RequiresApproval: true, ApprovalTimeoutHours: 1}}); err != nil {
		t.Fatalf("replace envs: %v", err)
	}
	got, _ = repo.GetPipeline(ctx, "", p.ID)
	if got.Name != "web-2" || len(got.WebhookSecretEnc) != 3 || len(got.Environments) != 1 {
		t.Fatalf("after update = %+v", got)
	}

	byRepo, err := repo.ListPipelinesByRepository(ctx, "https://github.com/acme/web.git")
	if err != nil || len(byRepo) != 1 || len(byRepo[0].Environments) != 1 {
		t.Fatalf("by repository = %v, %v", byRepo, err)
	}
	if ext, _ := repo.FindPipelineByRepository(ctx, "acme/web"); ext != nil {
		t.Fatal("legacy lookup must not match argo pipelines")
	}
	if list, err := repo.ListPipelines(ctx, "t1", "", 1, 20); err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}

	run := &domain.PipelineRun{PipelineID: p.ID, ClusterID: "default", Status: domain.StatusQueued, TriggerType: domain.TriggerPush, StartedAt: time.Now().Add(-2 * time.Hour), CreatedAt: time.Now()}
	if err := repo.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	started := time.Now().Add(-2 * time.Hour)
	err = repo.UpdateRun(ctx, run.ID, domain.RunUpdate{
		Status: domain.StatusAwaitingApproval, WorkflowName: "ci-abc", ImageRef: "r/t/web:1",
		Stages: []domain.StageRun{
			{Name: "build", Status: domain.StatusSuccess, Kind: domain.StageKindBuild, Position: 0, StartedAt: &started},
			{Name: "approve-prod", Status: domain.StatusAwaitingApproval, Kind: domain.StageKindApproval, Environment: "prod", Position: 10, StartedAt: &started},
		},
	})
	if err != nil {
		t.Fatalf("update run: %v", err)
	}
	// A second report must keep earlier fields and update stages in place.
	excerpt := "3 HIGH vulnerabilities"
	if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Stages: []domain.StageRun{{Name: "build", Status: domain.StatusSuccess, Kind: domain.StageKindBuild, LogExcerpt: &excerpt, StartedAt: &started}}}); err != nil {
		t.Fatalf("update run again: %v", err)
	}
	r, err := repo.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if r.Status != domain.StatusAwaitingApproval || r.WorkflowName != "ci-abc" || len(r.Stages) != 2 ||
		r.Stages[0].Name != "build" || r.Stages[0].LogExcerpt == nil || r.Stages[1].Environment != "prod" {
		t.Fatalf("run = %+v stages=%+v", r, r.Stages)
	}

	pending, err := repo.ListPendingApprovals(ctx)
	if err != nil || len(pending) != 1 || pending[0].Environment != "prod" || pending[0].TimeoutHours != 1 || pending[0].TenantID != "t1" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}

	if err := repo.CreateApproval(ctx, &domain.StageApproval{PipelineRunID: run.ID, Environment: "prod", Decision: domain.DecisionApproved, ActorEmail: "a@b", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("create approval: %v", err)
	}
	if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Status: domain.StatusSuccess}); err != nil {
		t.Fatal(err)
	}
	r, _ = repo.GetRun(ctx, run.ID)
	if len(r.Approvals) != 1 || r.FinishedAt == nil || r.DurationSec == nil {
		t.Fatalf("finished run = %+v", r)
	}
	if pending, _ := repo.ListPendingApprovals(ctx); len(pending) != 0 {
		t.Fatalf("finished runs must not have pending approvals: %+v", pending)
	}

	summary, err := repo.GetTenantRunSummary(ctx, "t1")
	if err != nil || summary.Successful != 1 {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
}

// A terminal status reported days late (build-service's stuck-run
// reconciler) carries the real finish time, so the run's duration isn't
// "until now"; a repeat report keeps the first finish time.
func TestRepository_UpdateRunBackdatedFinish(t *testing.T) {
	db := testDB(t)
	repo := NewRepository(db)
	ctx := context.Background()

	p := &domain.Pipeline{Paths: []string{},
		TenantID: "t1", ClusterID: "default", Name: "web", Repository: "acme/web", Branch: "main",
		Provider: domain.ProviderGitHub, TriggerEvents: []string{"push"},
		Branches: []string{"main"}, DockerfilePath: "Dockerfile",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := repo.CreatePipeline(ctx, p); err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	started := time.Now().Add(-96 * time.Hour)
	run := &domain.PipelineRun{PipelineID: p.ID, ClusterID: "default", Status: domain.StatusRunning, TriggerType: domain.TriggerManual, StartedAt: started, CreatedAt: started}
	if err := repo.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}

	finished := started.Add(10*time.Minute + 28*time.Second)
	if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Status: domain.StatusSuccess, FinishedAt: &finished}); err != nil {
		t.Fatalf("update run: %v", err)
	}
	r, err := repo.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if r.Status != domain.StatusSuccess || r.FinishedAt == nil || r.DurationSec == nil {
		t.Fatalf("run = %+v", r)
	}
	if !r.FinishedAt.Round(time.Second).Equal(finished.Round(time.Second)) {
		t.Errorf("finished_at = %v, want %v", r.FinishedAt, finished)
	}
	if d := *r.DurationSec; d < 627 || d > 629 {
		t.Errorf("duration_secs = %d, want ~628", d)
	}

	later := time.Now()
	if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Status: domain.StatusSuccess, FinishedAt: &later}); err != nil {
		t.Fatalf("repeat update: %v", err)
	}
	r, _ = repo.GetRun(ctx, run.ID)
	if !r.FinishedAt.Round(time.Second).Equal(finished.Round(time.Second)) {
		t.Errorf("repeat report moved finished_at to %v", r.FinishedAt)
	}
}

func newRunWithStages(t *testing.T, repo *Repository, stages ...domain.StageRun) *domain.PipelineRun {
	t.Helper()
	ctx := context.Background()
	p := &domain.Pipeline{Paths: []string{},
		TenantID: "t1", ClusterID: "default", Name: fmt.Sprintf("web-%d", time.Now().UnixNano()), Repository: "acme/web", Branch: "main",
		Provider: domain.ProviderGitHub, TriggerEvents: []string{"push"},
		Branches: []string{"main"}, DockerfilePath: "Dockerfile",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := repo.CreatePipeline(ctx, p); err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	run := &domain.PipelineRun{PipelineID: p.ID, ClusterID: "default", Status: domain.StatusRunning, TriggerType: domain.TriggerManual, StartedAt: time.Now().Add(-time.Hour), CreatedAt: time.Now()}
	if err := repo.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if len(stages) > 0 {
		if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Stages: stages}); err != nil {
			t.Fatalf("seed stages: %v", err)
		}
	}
	return run
}

func stageStatuses(t *testing.T, repo *Repository, runID string) map[string]domain.StageRun {
	t.Helper()
	r, err := repo.GetRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	out := map[string]domain.StageRun{}
	for _, s := range r.Stages {
		out[s.Name] = s
	}
	return out
}

// A run that finishes (here with no stage report, as the stuck-run
// reconciler sends) closes the stages it left open.
func TestRepository_TerminalRunClosesOpenStages(t *testing.T) {
	db := testDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	started := time.Now().Add(-50 * time.Minute)

	for _, tc := range []struct {
		run                domain.RunStatus
		wantRunning, wantQ domain.RunStatus
	}{
		{domain.StatusSuccess, domain.StatusSuccess, domain.StatusSkipped},
		{domain.StatusFailed, domain.StatusFailed, domain.StatusSkipped},
		{domain.StatusCancelled, domain.StatusCancelled, domain.StatusCancelled},
	} {
		t.Run(string(tc.run), func(t *testing.T) {
			run := newRunWithStages(t, repo,
				domain.StageRun{Name: "clone", Status: domain.StatusSuccess, Position: 0, StartedAt: &started, FinishedAt: &started},
				domain.StageRun{Name: "build", Status: domain.StatusRunning, Position: 1, StartedAt: &started},
				domain.StageRun{Name: "deploy", Status: domain.StatusQueued, Position: 2},
			)
			if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Status: tc.run}); err != nil {
				t.Fatalf("finish run: %v", err)
			}
			st := stageStatuses(t, repo, run.ID)
			if st["clone"].Status != domain.StatusSuccess {
				t.Errorf("finished stage changed to %s", st["clone"].Status)
			}
			if st["build"].Status != tc.wantRunning || st["build"].FinishedAt == nil {
				t.Errorf("running stage = %s (finished %v), want %s with a finish time", st["build"].Status, st["build"].FinishedAt, tc.wantRunning)
			}
			if st["deploy"].Status != tc.wantQ {
				t.Errorf("queued stage = %s, want %s", st["deploy"].Status, tc.wantQ)
			}
		})
	}
}

// A late report with no start time and status "queued" (a watcher resumed
// after the build pod was cleaned up) must not wipe what was recorded.
func TestRepository_StageReportKeepsStartAndProgress(t *testing.T) {
	db := testDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	started := time.Now().Add(-10 * time.Minute)
	run := newRunWithStages(t, repo, domain.StageRun{Name: "build", Status: domain.StatusRunning, StartedAt: &started})

	if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Stages: []domain.StageRun{{Name: "build", Status: domain.StatusQueued}}}); err != nil {
		t.Fatalf("late report: %v", err)
	}
	b := stageStatuses(t, repo, run.ID)["build"]
	if b.Status != domain.StatusRunning {
		t.Errorf("status went back to %s", b.Status)
	}
	if b.StartedAt == nil || !b.StartedAt.Round(time.Second).Equal(started.Round(time.Second)) {
		t.Errorf("started_at = %v, want %v", b.StartedAt, started)
	}
}

// The summary's average duration covers every finished success/failed
// run, not whichever status group the query returned last.
func TestRepository_RunSummaryAverageDuration(t *testing.T) {
	db := testDB(t)
	repo := NewRepository(db)
	ctx := context.Background()

	p := &domain.Pipeline{Paths: []string{},
		TenantID: "t-avg", ClusterID: "default", Name: "avg", Repository: "acme/avg", Branch: "main",
		Provider: domain.ProviderGitHub, TriggerEvents: []string{"push"},
		Branches: []string{"main"}, DockerfilePath: "Dockerfile",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := repo.CreatePipeline(ctx, p); err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	add := func(status domain.RunStatus, secs int) {
		started := time.Now().Add(-time.Hour)
		run := &domain.PipelineRun{PipelineID: p.ID, ClusterID: "default", Status: domain.StatusRunning, TriggerType: domain.TriggerManual, StartedAt: started, CreatedAt: started}
		if err := repo.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		if status == domain.StatusRunning {
			return
		}
		fin := started.Add(time.Duration(secs) * time.Second)
		if err := repo.UpdateRun(ctx, run.ID, domain.RunUpdate{Status: status, FinishedAt: &fin}); err != nil {
			t.Fatal(err)
		}
	}
	add(domain.StatusSuccess, 10)
	add(domain.StatusSuccess, 30)
	add(domain.StatusFailed, 100)
	add(domain.StatusCancelled, 5000) // not part of the average
	add(domain.StatusRunning, 0)

	for name, get := range map[string]func() (*domain.RunSummary, error){
		"tenant":   func() (*domain.RunSummary, error) { return repo.GetTenantRunSummary(ctx, "t-avg") },
		"pipeline": func() (*domain.RunSummary, error) { return repo.GetPipelineRunSummary(ctx, p.ID) },
	} {
		s, err := get()
		if err != nil {
			t.Fatalf("%s summary: %v", name, err)
		}
		if s.TotalRuns != 5 || s.Successful != 2 || s.Failed != 1 || s.Running != 1 {
			t.Errorf("%s counts = %+v", name, s)
		}
		if s.AvgDuration < 46.66 || s.AvgDuration > 46.67 {
			t.Errorf("%s avg duration = %v, want 46.67", name, s.AvgDuration)
		}
	}
}
