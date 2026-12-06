package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// EventPublisher sends pipeline events to a message broker.
type EventPublisher interface {
	PublishRunEvent(ctx context.Context, run *domain.PipelineRun) error
	// PublishEvent sends an arbitrary JSON payload under routingKey (e.g.
	// pipeline.run.approved).
	PublishEvent(ctx context.Context, routingKey string, payload interface{}) error
	Close() error
}
