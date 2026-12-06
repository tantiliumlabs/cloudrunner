package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/domain"
)

type OutcomeRepository struct {
	db *bun.DB
}

func NewOutcomeRepository(db *bun.DB) *OutcomeRepository {
	return &OutcomeRepository{db: db}
}

func (r *OutcomeRepository) Save(ctx context.Context, rec *domain.OutcomeRecord) error {
	_, err := r.db.NewInsert().Model(rec).Exec(ctx)
	return err
}

func (r *OutcomeRepository) MarkEffective(ctx context.Context, requestID string, effective bool) error {
	now := time.Now().UTC()
	_, err := r.db.NewUpdate().TableExpr("outcome_records").
		Set("effective = ?", effective).
		Set("validated_at = ?", now).
		Where("request_id = ?", requestID).
		Exec(ctx)
	return err
}

func (r *OutcomeRepository) List(ctx context.Context, clusterID string, limit int) ([]*domain.OutcomeRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	var records []*domain.OutcomeRecord
	q := r.db.NewSelect().Model(&records).OrderExpr("created_at DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list outcomes: %w", err)
	}
	return records, nil
}
