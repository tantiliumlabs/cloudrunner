package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/domain"
)

type RecommendationRepository interface {
	Save(ctx context.Context, rec *domain.Recommendation) error
	List(ctx context.Context, clusterID string, limit int) ([]*domain.Recommendation, error)
	// Dismiss marks a recommendation dismissed. A non-empty clusterID also
	// requires the row to belong to that cluster -- callers use this to
	// enforce tenant ownership without a separate existence check.
	Dismiss(ctx context.Context, id, clusterID string) error
}

type AIAdvisor interface {
	GenerateRecommendations(ctx context.Context, insight *domain.InsightMessage) ([]*domain.Recommendation, error)
}
