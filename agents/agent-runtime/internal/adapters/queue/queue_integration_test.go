package queue_test

// Integration tests against a real Postgres. They run when TEST_DATABASE_URL
// names a database the test may wipe (its "agents" schema is dropped first):
//
//	TEST_DATABASE_URL=postgres://postgres:pg@localhost:5432/agents?sslmode=disable go test ./internal/adapters/queue/

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/queue"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

const schema = "agents"

type env struct {
	db    *bun.DB
	pool  *pgxpool.Pool
	runs  *pgRepo.RunRepository
	usage *pgRepo.UsageRepository
}

func setup(t *testing.T) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "search_path") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "search_path=" + schema
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sqlDB := stdlib.OpenDBFromPool(pool)
	if _, err := sqlDB.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE; CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.Up(sqlDB, "../../../migrations"); err != nil {
		t.Fatal(err)
	}
	if err := queue.Migrate(ctx, pool, schema); err != nil {
		t.Fatal(err)
	}
	db := bun.NewDB(sqlDB, pgdialect.New())
	return &env{db: db, pool: pool, runs: pgRepo.NewRunRepository(db), usage: pgRepo.NewUsageRepository(db)}
}

// scriptedRunner fails or succeeds per attempt and meters one call per
// attempt, the way the real runner's model calls do.
type scriptedRunner struct {
	usage    ports.UsageRepository
	results  func(attempt int) error
	block    chan struct{} // if set, Execute waits on it
	attempts atomic.Int32
}

func (r *scriptedRunner) Execute(ctx context.Context, run *domain.AgentRun, _ chan<- domain.SSEEvent) error {
	n := int(r.attempts.Add(1))
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	_ = r.usage.RecordUsage(ctx, &domain.LLMUsage{
		CreatedAt: time.Now().UTC(), TenantID: run.TenantID, Kind: domain.UsageRun, RunID: run.ID,
		AgentType: string(run.AgentType), Model: "anthropic/claude-sonnet-5-5",
		InputTokens: 1000, OutputTokens: 100, CostUSD: 0.003, Priced: true,
	})
	return r.results(n)
}

type broadcaster struct{}

func (broadcaster) NewSink(string) (chan<- domain.SSEEvent, func()) {
	ch := make(chan domain.SSEEvent, 16)
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	return ch, func() { close(ch); <-done }
}
func (broadcaster) Subscribe(string) <-chan domain.SSEEvent    { return nil }
func (broadcaster) Unsubscribe(string, <-chan domain.SSEEvent) {}

func start(t *testing.T, e *env, r *scriptedRunner) *services.RunService {
	t.Helper()
	svc := services.NewRunService(e.runs, r, broadcaster{}, services.WithUsage(e.usage))
	q, err := queue.New(e.pool, e.db, svc, queue.Config{Schema: schema, Workers: 2, RunTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetQueue(q)
	ctx, cancel := context.WithCancel(context.Background())
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		q.Stop(sctx)
		cancel()
	})
	return svc
}

func waitFinished(t *testing.T, e *env, id string) *domain.AgentRun {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		run, err := e.runs.GetRun(context.Background(), id)
		if err == nil && run.Status.Finished() {
			return run
		}
		time.Sleep(100 * time.Millisecond)
	}
	run, _ := e.runs.GetRun(context.Background(), id)
	t.Fatalf("run %s did not finish: %+v", id, run)
	return nil
}

// jobState waits for the run's job to reach want (River records completion
// asynchronously, just after the run row) and returns the last state seen.
func jobState(t *testing.T, e *env, runID, want string) string {
	t.Helper()
	var state string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		err := e.pool.QueryRow(context.Background(),
			"SELECT state FROM "+schema+".river_job WHERE kind = 'agent_run' AND args->>'run_id' = $1", runID).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		if state == want {
			break
		}
	}
	return state
}

func TestDurableRuns(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	t.Run("completes and records usage", func(t *testing.T) {
		r := &scriptedRunner{usage: e.usage, results: func(int) error { return nil }}
		svc := start(t, e, r)
		run, err := svc.CreateRun(ctx, domain.AgentTypeCost, "c1", "", "tenant-a", "check costs", "manual")
		if err != nil {
			t.Fatal(err)
		}
		got := waitFinished(t, e, run.ID)
		if got.Status != domain.RunStatusCompleted || got.Attempts != 1 || got.FinishedAt == nil {
			t.Fatalf("run %+v", got)
		}
		if got.InputTokens != 1000 || got.OutputTokens != 100 || got.TokensUsed != 1100 || got.Model != "anthropic/claude-sonnet-5-5" || got.CostUSD < 0.0029 {
			t.Fatalf("usage not filled: %+v", got)
		}
		if s := jobState(t, e, run.ID, "completed"); s != "completed" {
			t.Fatalf("job state %s", s)
		}
	})

	t.Run("retries a transient failure", func(t *testing.T) {
		r := &scriptedRunner{usage: e.usage, results: func(n int) error {
			if n == 1 {
				return &llm.ProviderError{Provider: "anthropic", Status: 529, Retryable: true, Err: errors.New("overloaded")}
			}
			return nil
		}}
		svc := start(t, e, r)
		run, err := svc.CreateRun(ctx, domain.AgentTypeSRE, "c2", "", "", "investigate", "manual")
		if err != nil {
			t.Fatal(err)
		}
		got := waitFinished(t, e, run.ID)
		if got.Status != domain.RunStatusCompleted || got.Attempts != 2 {
			t.Fatalf("run %+v", got)
		}
		// Both attempts cost money and count.
		if got.InputTokens != 2000 || got.CostUSD < 0.0059 {
			t.Fatalf("usage across attempts: %+v", got)
		}
	})

	t.Run("does not retry a permanent failure", func(t *testing.T) {
		r := &scriptedRunner{usage: e.usage, results: func(int) error {
			return &domain.UserError{Msg: "No Anthropic API key is configured for this account."}
		}}
		svc := start(t, e, r)
		run, err := svc.CreateRun(ctx, domain.AgentTypeSecurity, "c3", "", "tenant-b", "audit", "manual")
		if err != nil {
			t.Fatal(err)
		}
		got := waitFinished(t, e, run.ID)
		if got.Status != domain.RunStatusFailed || got.Attempts != 1 || !strings.Contains(got.Summary, "No Anthropic API key") {
			t.Fatalf("run %+v", got)
		}
		if s := jobState(t, e, run.ID, "cancelled"); s != "cancelled" {
			t.Fatalf("job state %s, want cancelled", s)
		}
		if n := r.attempts.Load(); n != 1 {
			t.Fatalf("attempts %d", n)
		}
	})

	t.Run("one automatic run per cluster at a time", func(t *testing.T) {
		r := &scriptedRunner{usage: e.usage, results: func(int) error { return nil }, block: make(chan struct{})}
		svc := start(t, e, r)
		trigger := services.NewAnomalyTrigger(svc, nil, "high")
		anomaly := &domain.AnomalyEvent{AnomalyID: "a1", ClusterID: "storm", Metric: "cpu_usage_pct", Severity: "critical"}
		var wg sync.WaitGroup
		for range 5 {
			wg.Add(1)
			go func() { defer wg.Done(); _, _ = trigger.Handle(ctx, anomaly) }()
		}
		wg.Wait()
		runs, err := e.runs.ListRuns(ctx, ports.RunFilter{ClusterID: "storm"})
		if err != nil || len(runs) != 1 {
			t.Fatalf("runs %d err %v", len(runs), err)
		}
		close(r.block)
		waitFinished(t, e, runs[0].ID)
		// Once it finishes, the next anomaly starts a new run.
		if res, err := trigger.Handle(ctx, anomaly); err != nil || res.Status != services.AnomalyStarted {
			t.Fatalf("after finish: %+v %v", res, err)
		}
		runs, _ = e.runs.ListRuns(ctx, ports.RunFilter{ClusterID: "storm"})
		if len(runs) != 2 {
			t.Fatalf("after finish: runs %d", len(runs))
		}
		waitFinished(t, e, runs[0].ID)
	})

	t.Run("an enqueue that fails stores nothing", func(t *testing.T) {
		r := &scriptedRunner{usage: e.usage, results: func(int) error { return nil }}
		svc := start(t, e, r)
		run, err := svc.CreateRun(ctx, domain.AgentTypeCost, "c4", "", "", "x", "manual")
		if err != nil {
			t.Fatal(err)
		}
		waitFinished(t, e, run.ID)
		q, _ := queue.New(e.pool, e.db, svc, queue.Config{Schema: schema})
		dup := *run // same primary key: the insert fails
		if err := q.Enqueue(ctx, &dup); err == nil {
			t.Fatal("duplicate run enqueued")
		}
		var jobs int
		_ = e.pool.QueryRow(ctx, "SELECT count(*) FROM "+schema+".river_job WHERE args->>'run_id' = $1", run.ID).Scan(&jobs)
		if jobs != 1 {
			t.Fatalf("jobs for run = %d, want 1", jobs)
		}
	})

	t.Run("reaps runs whose execution is gone", func(t *testing.T) {
		stale := &domain.AgentRun{ID: "stale-1", AgentType: domain.AgentTypeCost, Status: domain.RunStatusRunning, Prompt: "x", Trigger: "auto", StartedAt: time.Now().UTC().Add(-5 * time.Hour)}
		if err := e.runs.CreateRun(ctx, stale); err != nil {
			t.Fatal(err)
		}
		svc := services.NewRunService(e.runs, nil, broadcaster{})
		n, err := svc.ReapStaleRuns(ctx, 3*time.Hour)
		if err != nil || n != 1 {
			t.Fatalf("reaped %d err %v", n, err)
		}
		got, _ := e.runs.GetRun(ctx, "stale-1")
		if got.Status != domain.RunStatusFailed || got.FinishedAt == nil {
			t.Fatalf("stale run %+v", got)
		}
	})
}

func TestUsageReportsAndBudget(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	rows := []domain.LLMUsage{
		{TenantID: "t1", Kind: domain.UsageRun, Model: "anthropic/claude-opus-5-5", InputTokens: 10, CostUSD: 4, Priced: true},
		{TenantID: "t1", Kind: domain.UsageChat, Model: "anthropic/claude-sonnet-5-5", InputTokens: 5, CostUSD: 1, Priced: true},
		{TenantID: "t2", Kind: domain.UsageRun, Model: "openai/gpt-x", InputTokens: 7, Priced: false},
		{TenantID: "", Kind: domain.UsageRun, Model: "anthropic/claude-haiku-5-5", InputTokens: 3, CostUSD: 0.5, Priced: true},
		// Last month: outside the monthly budget window.
		{TenantID: "t1", Kind: domain.UsageRun, Model: "anthropic/claude-opus-5-5", CostUSD: 100, Priced: true, CreatedAt: usage.MonthStart(now).Add(-time.Hour)},
	}
	for i := range rows {
		if rows[i].CreatedAt.IsZero() {
			rows[i].CreatedAt = now
		}
		if err := e.usage.RecordUsage(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	month := ports.UsageQuery{From: usage.MonthStart(now), To: now.Add(time.Hour)}

	q := month
	q.AllTenants, q.GroupBy = true, "tenant"
	byTenant, err := e.usage.Totals(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]domain.UsageTotal{}
	for _, g := range byTenant {
		got[g.Key] = g
	}
	if got["t1"].CostUSD != 5 || got["t1"].Calls != 2 || got["t2"].Unpriced != 1 || got[""].CostUSD != 0.5 {
		t.Fatalf("by tenant %+v", byTenant)
	}

	q = month
	q.TenantID, q.GroupBy = "t1", "kind"
	byKind, _ := e.usage.Totals(ctx, q)
	if len(byKind) != 2 || byKind[0].Key != "run" || byKind[0].CostUSD != 4 {
		t.Fatalf("t1 by kind %+v", byKind)
	}
	q.GroupBy = "day"
	if byDay, _ := e.usage.Totals(ctx, q); len(byDay) != 1 || byDay[0].Key != now.Format(time.DateOnly) {
		t.Fatalf("by day %+v", byDay)
	}
	q.GroupBy = "nonsense"
	if _, err := e.usage.Totals(ctx, q); err == nil {
		t.Fatal("unknown group accepted")
	}

	b := usage.NewBudget(e.usage, 5, 0)
	if err := b.Check(ctx, &llm.Request{Tenant: "t1"}); !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("t1 at its $5 cap: %v", err)
	}
	if err := b.Check(ctx, &llm.Request{Tenant: "t2"}); err != nil {
		t.Fatalf("t2 under cap: %v", err)
	}
	if err := b.Check(ctx, &llm.Request{}); err != nil {
		t.Fatalf("platform has no cap: %v", err)
	}
}

func TestRunHistoryIsStored(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := e.runs.CreateRun(ctx, &domain.AgentRun{ID: "h1", AgentType: domain.AgentTypeSRE, Prompt: "p", Status: domain.RunStatusRunning, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := e.runs.SaveMessages(ctx, []*domain.AgentMessage{
		{ID: "m1", RunID: "h1", Role: domain.MessageThinking, Content: "hmm", Attempt: 2, CreatedAt: now},
		{ID: "m2", RunID: "h1", Role: domain.MessageAssistant, Content: "answer", Attempt: 2, CreatedAt: now.Add(time.Microsecond)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.runs.SaveToolCall(ctx, &domain.AgentToolCall{ID: "c1", RunID: "h1", ToolName: "get_pods", IsError: true, Attempt: 2, CreatedAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	steps, err := services.NewRunService(e.runs, nil, nil).History(ctx, "h1", "")
	if err != nil || len(steps) != 3 || steps[0].Content != "hmm" || steps[1].Content != "answer" || !steps[2].IsError || steps[2].Attempt != 2 {
		t.Fatalf("%+v %v", steps, err)
	}
}
