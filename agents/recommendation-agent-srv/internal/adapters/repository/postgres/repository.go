package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/domain"
)

type RecommendationRepository struct {
	db *bun.DB
}

func NewRecommendationRepository(db *bun.DB) *RecommendationRepository {
	return &RecommendationRepository{db: db}
}

func (r *RecommendationRepository) Save(ctx context.Context, rec *domain.Recommendation) error {
	_, err := r.db.NewInsert().Model(rec).Exec(ctx)
	return err
}

func (r *RecommendationRepository) List(ctx context.Context, clusterID string, limit int) ([]*domain.Recommendation, error) {
	if limit <= 0 {
		limit = 50
	}
	var recs []*domain.Recommendation
	q := r.db.NewSelect().Model(&recs).
		Where("dismissed = false").
		OrderExpr("generated_at DESC").
		Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list recommendations: %w", err)
	}
	return recs, nil
}

func (r *RecommendationRepository) Dismiss(ctx context.Context, id, clusterID string) error {
	q := r.db.NewUpdate().TableExpr("recommendations").
		Set("dismissed = true").
		Where("id = ?", id)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	res, err := q.Exec(ctx)
	if err != nil {
		return err
	}
	if clusterID != "" {
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
	}
	return nil
}
