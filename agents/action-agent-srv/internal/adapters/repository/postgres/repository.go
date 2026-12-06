package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

type ActionRepository struct {
	db *bun.DB
}

func NewActionRepository(db *bun.DB) *ActionRepository {
	return &ActionRepository{db: db}
}

func (r *ActionRepository) Save(ctx context.Context, req *domain.ActionRequest) error {
	_, err := r.db.NewInsert().Model(req).Exec(ctx)
	return err
}

func (r *ActionRepository) Update(ctx context.Context, req *domain.ActionRequest) error {
	_, err := r.db.NewUpdate().Model(req).WherePK().Exec(ctx)
	return err
}

func (r *ActionRepository) List(ctx context.Context, clusterID string, limit int) ([]*domain.ActionRequest, error) {
	if limit <= 0 {
		limit = 50
	}
	var reqs []*domain.ActionRequest
	q := r.db.NewSelect().Model(&reqs).OrderExpr("created_at DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list actions: %w", err)
	}
	return reqs, nil
}

func (r *ActionRepository) Get(ctx context.Context, id string) (*domain.ActionRequest, error) {
	var req domain.ActionRequest
	err := r.db.NewSelect().Model(&req).Where("id = ?", id).Scan(ctx)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &req, err
}
