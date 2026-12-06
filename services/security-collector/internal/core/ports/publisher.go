package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
)

// PostureSnapshotPublisher publishes full posture snapshots to downstream consumers (e.g., security-api).
// Implementations should be resilient to transient messaging errors.
type PostureSnapshotPublisher interface {
	PublishPostureSnapshot(ctx context.Context, report *domain.SecurityPostureReport) error
	Close() error
}
