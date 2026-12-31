package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

type ApprovalRepository struct {
	db *bun.DB
}

func NewApprovalRepository(db *bun.DB) *ApprovalRepository {
	return &ApprovalRepository{db: db}
}

func (r *ApprovalRepository) CreateApproval(ctx context.Context, a *domain.Approval) error {
	_, err := r.db.NewInsert().Model(a).Exec(ctx)
	return err
}

func (r *ApprovalRepository) GetApproval(ctx context.Context, id string) (*domain.Approval, error) {
	a := &domain.Approval{}
	err := r.db.NewSelect().Model(a).Where("id = ?", id).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrApprovalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get approval %s: %w", id, err)
	}
	return a, nil
}

func (r *ApprovalRepository) ListApprovals(ctx context.Context, f ports.ApprovalFilter) ([]*domain.Approval, error) {
	var out []*domain.Approval
	q := r.db.NewSelect().Model(&out).OrderExpr("created_at DESC")
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.TenantID != "" {
		q = q.Where("tenant_id = ?", f.TenantID)
	}
	if f.RunID != "" {
		q = q.Where("run_id = ?", f.RunID)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if err := q.Limit(limit).Scan(ctx); err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	return out, nil
}

func (r *ApprovalRepository) TransitionApproval(ctx context.Context, id string, from, to domain.ApprovalStatus, decidedBy, note, result string) error {
	q := r.db.NewUpdate().Model((*domain.Approval)(nil)).
		Set("status = ?", to).
		Where("id = ?", id).
		Where("status = ?", from)
	if decidedBy != "" {
		q = q.Set("decided_by = ?", decidedBy).Set("decided_at = ?", time.Now().UTC())
	}
	if note != "" {
		q = q.Set("decision_note = ?", note)
	}
	if result != "" {
		q = q.Set("result = ?", result)
	}
	res, err := q.Exec(ctx)
	if err != nil {
		return fmt.Errorf("transition approval %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrApprovalNotPending
	}
	return nil
}

func (r *ApprovalRepository) BeginCall(ctx context.Context, c domain.ToolCallKey) (*domain.ToolCallKey, bool, error) {
	c.Status = domain.ToolCallStarted
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	res, err := r.db.NewInsert().Model(&c).On("CONFLICT (run_id, call_id) DO NOTHING").Exec(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin tool call: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return &c, true, nil
	}
	existing := &domain.ToolCallKey{}
	if err := r.db.NewSelect().Model(existing).Where("run_id = ? AND call_id = ?", c.RunID, c.CallID).Scan(ctx); err != nil {
		return nil, false, fmt.Errorf("read tool call key: %w", err)
	}
	return existing, false, nil
}

func (r *ApprovalRepository) FinishCall(ctx context.Context, runID, callID, output string, isError bool) error {
	now := time.Now().UTC()
	_, err := r.db.NewUpdate().Model((*domain.ToolCallKey)(nil)).
		Set("status = ?", domain.ToolCallDone).Set("output = ?", output).Set("is_error = ?", isError).Set("finished_at = ?", now).
		Where("run_id = ? AND call_id = ?", runID, callID).Exec(ctx)
	return err
}
