package services

import (
	"context"
	"log/slog"

	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/ports"
)

type RecommendationService struct {
	repo    ports.RecommendationRepository
	advisor ports.AIAdvisor
}

func NewRecommendationService(repo ports.RecommendationRepository, advisor ports.AIAdvisor) *RecommendationService {
	return &RecommendationService{repo: repo, advisor: advisor}
}

func (s *RecommendationService) ProcessInsight(ctx context.Context, insight *domain.InsightMessage) error {
	if s.advisor == nil {
		slog.Warn("ai advisor not configured, skipping recommendation generation")
		return nil
	}
	recs, err := s.advisor.GenerateRecommendations(ctx, insight)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if err := s.repo.Save(ctx, rec); err != nil {
			slog.Warn("save recommendation", "err", err)
		}
	}
	slog.Info("generated recommendations", "cluster", insight.ClusterID, "count", len(recs))
	return nil
}

func (s *RecommendationService) ListRecommendations(ctx context.Context, clusterID string, limit int) ([]*domain.Recommendation, error) {
	return s.repo.List(ctx, clusterID, limit)
}

func (s *RecommendationService) DismissRecommendation(ctx context.Context, id, clusterID string) error {
	return s.repo.Dismiss(ctx, id, clusterID)
}
