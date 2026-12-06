package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/domain"
)

type TelemetryRepository interface {
	Save(ctx context.Context, snapshot *domain.TelemetrySnapshot) error
	SaveEvent(ctx context.Context, event *domain.ClusterEvent) error
	Latest(ctx context.Context, clusterID string) (*domain.TelemetrySnapshot, error)
	History(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.TelemetrySnapshot, error)
	RecentEvents(ctx context.Context, clusterID string, limit int) ([]*domain.ClusterEvent, error)
	ClusterIDs(ctx context.Context) ([]string, error)
}

type TelemetryPublisher interface {
	Publish(ctx context.Context, msg *domain.TelemetryPublishMessage) error
	Close() error
}

// CollectionTarget is an upstream source to scrape. A non-empty Namespace
// marks a per-tenant target -- scrapeK8sMonitor calls k8s-monitor's
// namespace-scoped endpoints (/api/health/namespace, /api/cost/namespace)
// instead of its cluster-wide ones for these.
type CollectionTarget struct {
	ClusterID string
	Namespace string
	BaseURL   string
	Source    string // k8s-monitor | security-api | cicd-gateway
}
