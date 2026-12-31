package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

type RunRepository struct {
	db *bun.DB
}

func NewRunRepository(db *bun.DB) *RunRepository {
	return &RunRepository{db: db}
}

func (r *RunRepository) CreateRun(ctx context.Context, run *domain.AgentRun) error {
	_, err := r.db.NewInsert().Model(run).Exec(ctx)
	return MapRunInsertErr(err)
}

// InsertRun inserts a run inside an existing transaction.
func InsertRun(ctx context.Context, db bun.IDB, run *domain.AgentRun) error {
	_, err := db.NewInsert().Model(run).Exec(ctx)
	return MapRunInsertErr(err)
}

// MapRunInsertErr turns the one-active-automatic-run constraint into
// domain.ErrRunAlreadyActive.
func MapRunInsertErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_runs_one_active_auto" {
		return domain.ErrRunAlreadyActive
	}
	return err
}

// FailStaleRuns marks runs still pending or running that started before a
// time as failed; their executions are gone (retries exhausted, or lost
// before the durable queue).
func (r *RunRepository) FailStaleRuns(ctx context.Context, startedBefore time.Time, summary string) (int, error) {
	res, err := r.db.NewUpdate().Model((*domain.AgentRun)(nil)).
		Set("status = ?", domain.RunStatusFailed).
		Set("summary = ?", summary).
		Set("finished_at = ?", time.Now().UTC()).
		Where("status IN (?)", bun.List([]domain.RunStatus{domain.RunStatusPending, domain.RunStatusRunning})).
		Where("started_at < ?", startedBefore).
		Exec(ctx)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (r *RunRepository) UpdateRun(ctx context.Context, run *domain.AgentRun) error {
	_, err := r.db.NewUpdate().Model(run).WherePK().Exec(ctx)
	return err
}

func (r *RunRepository) GetRun(ctx context.Context, id string) (*domain.AgentRun, error) {
	run := &domain.AgentRun{}
	err := r.db.NewSelect().Model(run).Where("id = ?", id).Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("get run %s: %w", id, err)
	}
	return run, nil
}

func (r *RunRepository) ListRuns(ctx context.Context, filter ports.RunFilter) ([]*domain.AgentRun, error) {
	var runs []*domain.AgentRun
	q := r.db.NewSelect().Model(&runs).OrderExpr("started_at DESC, id DESC")
	if filter.AgentType != "" {
		q = q.Where("agent_type = ?", filter.AgentType)
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.ClusterID != "" {
		q = q.Where("cluster_id = ?", filter.ClusterID)
	}
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	if filter.Trigger != "" {
		q = q.Where("trigger = ?", filter.Trigger)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	q = q.Limit(min(limit, 200))
	if filter.Offset > 0 {
		q = q.Offset(filter.Offset)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	return runs, nil
}

func (r *RunRepository) SaveToolCall(ctx context.Context, tc *domain.AgentToolCall) error {
	_, err := r.db.NewInsert().Model(tc).Exec(ctx)
	return err
}

func (r *RunRepository) ListToolCalls(ctx context.Context, runID string) ([]*domain.AgentToolCall, error) {
	var tcs []*domain.AgentToolCall
	err := r.db.NewSelect().Model(&tcs).Where("run_id = ?", runID).OrderExpr("created_at ASC").Scan(ctx)
	return tcs, err
}

func (r *RunRepository) SaveMessages(ctx context.Context, msgs []*domain.AgentMessage) error {
	_, err := r.db.NewInsert().Model(&msgs).Exec(ctx)
	return err
}

func (r *RunRepository) ListMessages(ctx context.Context, runID string) ([]*domain.AgentMessage, error) {
	var msgs []*domain.AgentMessage
	err := r.db.NewSelect().Model(&msgs).Where("run_id = ?", runID).OrderExpr("created_at ASC").Scan(ctx)
	return msgs, err
}

type runCheckpoint struct {
	bun.BaseModel `bun:"table:agents.run_checkpoints"`
	RunID         string          `bun:"run_id,pk"`
	Iterations    int             `bun:"iterations"`
	Messages      json.RawMessage `bun:"messages,type:jsonb"`
	UpdatedAt     time.Time       `bun:"updated_at"`
}

func (r *RunRepository) SaveCheckpoint(ctx context.Context, runID string, iterations int, messages []byte) error {
	cp := &runCheckpoint{RunID: runID, Iterations: iterations, Messages: messages, UpdatedAt: time.Now().UTC()}
	_, err := r.db.NewInsert().Model(cp).
		On("CONFLICT (run_id) DO UPDATE").
		Set("iterations = EXCLUDED.iterations, messages = EXCLUDED.messages, updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *RunRepository) LoadCheckpoint(ctx context.Context, runID string) ([]byte, int, error) {
	cp := &runCheckpoint{}
	err := r.db.NewSelect().Model(cp).Where("run_id = ?", runID).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return cp.Messages, cp.Iterations, nil
}

func (r *RunRepository) DeleteCheckpoint(ctx context.Context, runID string) error {
	_, err := r.db.NewDelete().Model((*runCheckpoint)(nil)).Where("run_id = ?", runID).Exec(ctx)
	return err
}

func (r *RunRepository) PruneCheckpoints(ctx context.Context) (int, error) {
	res, err := r.db.NewDelete().Model((*runCheckpoint)(nil)).
		Where("run_id IN (SELECT id FROM agents.runs WHERE status NOT IN (?))",
			bun.List([]domain.RunStatus{domain.RunStatusPending, domain.RunStatusRunning})).
		Exec(ctx)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
