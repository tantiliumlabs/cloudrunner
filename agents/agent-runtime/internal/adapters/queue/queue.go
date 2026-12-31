// Package queue executes agent runs from a durable Postgres queue (River).
// A run is stored and queued in one transaction; a worker on any replica
// executes it, retries it after a transient failure, and rescues it if the
// replica that held it dies.
package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/uptrace/bun"

	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// RunQueueName is the River queue agent runs execute on.
const RunQueueName = "agent_runs"

// MaxAttempts is how many times a run is executed before it fails for good.
const MaxAttempts = 3

// RunArgs queues one run's execution.
type RunArgs struct {
	RunID string `json:"run_id"`
}

func (RunArgs) Kind() string { return "agent_run" }

func (RunArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: RunQueueName, MaxAttempts: MaxAttempts}
}

// reapArgs is the periodic job that fails runs whose executions are gone.
type reapArgs struct{}

func (reapArgs) Kind() string { return "agent_run_reap" }

// Executor executes one attempt of a run (services.RunService).
type Executor interface {
	ExecuteRun(ctx context.Context, runID string, attempt int, final bool) error
	ReapStaleRuns(ctx context.Context, olderThan time.Duration) (int, error)
}

// Config tunes the queue.
type Config struct {
	Schema string
	// Workers is how many runs one replica executes at once.
	Workers int
	// RunTimeout bounds one attempt.
	RunTimeout time.Duration
}

func (c *Config) defaults() {
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.RunTimeout <= 0 {
		c.RunTimeout = 20 * time.Minute
	}
}

// Queue enqueues and works runs.
type Queue struct {
	db       *bun.DB
	inserter *river.Client[*sql.Tx]
	worker   *river.Client[pgx.Tx]
}

// Migrate creates or upgrades River's tables in the schema.
func Migrate(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	m, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Schema: schema})
	if err != nil {
		return err
	}
	_, err = m.Migrate(ctx, rivermigrate.DirectionUp, nil)
	return err
}

// New builds the queue. The pool works jobs; db (on the same database) stores
// runs, and enqueues inside its transactions.
func New(pool *pgxpool.Pool, db *bun.DB, exec Executor, cfg Config) (*Queue, error) {
	cfg.defaults()
	workers := river.NewWorkers()
	if err := river.AddWorkerSafely(workers, &runWorker{exec: exec, timeout: cfg.RunTimeout}); err != nil {
		return nil, err
	}
	// Longer than any run can take, retries and rescues included.
	staleAfter := time.Duration(MaxAttempts)*(cfg.RunTimeout+cfg.RunTimeout+5*time.Minute) + 10*time.Minute
	if err := river.AddWorkerSafely(workers, &reapWorker{exec: exec, staleAfter: staleAfter}); err != nil {
		return nil, err
	}
	worker, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: cfg.Schema,
		Queues: map[string]river.QueueConfig{
			RunQueueName:       {MaxWorkers: cfg.Workers},
			river.QueueDefault: {MaxWorkers: 1},
		},
		Workers: workers,
		// A replica that dies mid-run leaves its job running; another
		// replica picks it up once the attempt could no longer be alive.
		RescueStuckJobsAfter: cfg.RunTimeout + 5*time.Minute,
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(river.PeriodicInterval(10*time.Minute),
				func() (river.JobArgs, *river.InsertOpts) { return reapArgs{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true}),
		},
		Logger: slog.Default(),
	})
	if err != nil {
		return nil, fmt.Errorf("river worker client: %w", err)
	}
	// Insert-only client over database/sql, so a job joins the bun
	// transaction that stores its run.
	inserter, err := river.NewClient(riverdatabasesql.New(db.DB), &river.Config{Schema: cfg.Schema})
	if err != nil {
		return nil, fmt.Errorf("river insert client: %w", err)
	}
	return &Queue{db: db, inserter: inserter, worker: worker}, nil
}

// Enqueue stores the run and queues it atomically.
func (q *Queue) Enqueue(ctx context.Context, run *domain.AgentRun) error {
	return q.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := pgRepo.InsertRun(ctx, tx, run); err != nil {
			return err
		}
		_, err := q.inserter.InsertTx(ctx, tx.Tx, RunArgs{RunID: run.ID}, nil)
		return err
	})
}

// Start begins working runs.
func (q *Queue) Start(ctx context.Context) error { return q.worker.Start(ctx) }

// Stop lets running runs finish within ctx's deadline, then cancels the rest;
// cancelled runs go back to pending and are retried by another replica.
func (q *Queue) Stop(ctx context.Context) {
	if err := q.worker.Stop(ctx); err != nil {
		slog.Warn("runs still executing at shutdown; cancelling them for retry elsewhere", "err", err)
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = q.worker.StopAndCancel(cctx)
	}
}

type runWorker struct {
	river.WorkerDefaults[RunArgs]
	exec    Executor
	timeout time.Duration
}

func (w *runWorker) Timeout(*river.Job[RunArgs]) time.Duration { return w.timeout }

func (w *runWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	// A shutdown cancels ctx; River then makes the job available again at
	// once without using up the attempt, and another replica resumes the
	// run from its checkpoint.
	err := w.exec.ExecuteRun(ctx, job.Args.RunID, job.Attempt, job.Attempt >= job.MaxAttempts)
	if errors.Is(err, domain.ErrRunNotRetryable) {
		// Recorded on the run already; retrying would only repeat it.
		return river.JobCancel(err)
	}
	return err
}

type reapWorker struct {
	river.WorkerDefaults[reapArgs]
	exec       Executor
	staleAfter time.Duration
}

func (w *reapWorker) Work(ctx context.Context, _ *river.Job[reapArgs]) error {
	n, err := w.exec.ReapStaleRuns(ctx, w.staleAfter)
	if n > 0 {
		slog.Warn("failed runs that stopped without finishing", "count", n)
	}
	return err
}
