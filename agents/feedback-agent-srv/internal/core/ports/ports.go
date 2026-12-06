package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/domain"
)

type OutcomeRepository interface {
	Save(ctx context.Context, rec *domain.OutcomeRecord) error
	MarkEffective(ctx context.Context, requestID string, effective bool) error
	List(ctx context.Context, clusterID string, limit int) ([]*domain.OutcomeRecord, error)
}

type FeedbackPublisher interface {
	Publish(ctx context.Context, sig *domain.FeedbackSignal) error
	Close()
}
