package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
)

type AnalysisRepository interface {
	SaveResult(ctx context.Context, r *domain.AnalysisResult) error
	GetResults(ctx context.Context, clusterID string, limit int) ([]*domain.AnalysisResult, error)
	LatestResult(ctx context.Context, clusterID string) (*domain.AnalysisResult, error)
	SaveFeedback(ctx context.Context, sig *domain.FeedbackSignal) error
}

type DecisionPublisher interface {
	Publish(ctx context.Context, msg *domain.DecisionPublishMessage) error
	Close()
}

type InsightPublisher interface {
	Publish(ctx context.Context, msg *domain.InsightPublishMessage) error
	Close()
}

type TelemetryConsumer interface {
	Start(ctx context.Context, handler func(ctx context.Context, clusterID string, metrics map[string]float64) error) error
	Close()
}
