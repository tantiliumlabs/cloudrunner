package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

// EventPublisher publishes anomaly-related events to a message broker.
type EventPublisher interface {
	PublishRemediation(ctx context.Context, log *domain.RemediationLog) error
	Close()
}
