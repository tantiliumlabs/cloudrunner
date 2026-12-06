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
