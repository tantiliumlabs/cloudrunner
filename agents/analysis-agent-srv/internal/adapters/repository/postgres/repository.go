package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
)

type AnalysisRepository struct {
	db *bun.DB
}

func NewAnalysisRepository(db *bun.DB) *AnalysisRepository {
	return &AnalysisRepository{db: db}
}

func (r *AnalysisRepository) SaveResult(ctx context.Context, result *domain.AnalysisResult) error {
	_, err := r.db.NewInsert().Model(result).
		On("CONFLICT (id) DO UPDATE").
		Exec(ctx)
	return err
}

func (r *AnalysisRepository) GetResults(ctx context.Context, clusterID string, limit int) ([]*domain.AnalysisResult, error) {
	if limit <= 0 {
		limit = 50
	}
	var results []*domain.AnalysisResult
	q := r.db.NewSelect().Model(&results).OrderExpr("timestamp DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("get results: %w", err)
	}
	return results, nil
}

func (r *AnalysisRepository) LatestResult(ctx context.Context, clusterID string) (*domain.AnalysisResult, error) {
	var result domain.AnalysisResult
	q := r.db.NewSelect().Model(&result).OrderExpr("timestamp DESC").Limit(1)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("latest result: %w", err)
	}
	return &result, nil
}

func (r *AnalysisRepository) SaveFeedback(ctx context.Context, sig *domain.FeedbackSignal) error {
	_, err := r.db.NewInsert().Model(sig).Exec(ctx)
	return err
}
