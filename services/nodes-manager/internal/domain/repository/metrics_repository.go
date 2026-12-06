package repository

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// MetricsRepository defines the interface for metrics data operations
type MetricsRepository interface {
	// SaveClusterMetrics saves cluster metrics
	SaveClusterMetrics(ctx context.Context, metrics *entity.ClusterMetrics) error

	// GetClusterMetrics retrieves the latest cluster metrics
	GetClusterMetrics(ctx context.Context, clusterID string) (*entity.ClusterMetrics, error)

	// GetClusterMetricsHistory retrieves historical cluster metrics
	GetClusterMetricsHistory(ctx context.Context, clusterID string, limit int) ([]*entity.ClusterMetrics, error)

	// SaveNodeMetrics saves node metrics
	SaveNodeMetrics(ctx context.Context, metrics *entity.NodeMetrics) error

	// GetNodeMetrics retrieves the latest metrics for a node
	GetNodeMetrics(ctx context.Context, nodeID string) (*entity.NodeMetrics, error)

	// GetNodeMetricsHistory retrieves historical metrics for a node
	GetNodeMetricsHistory(ctx context.Context, nodeID string, limit int) ([]*entity.NodeMetrics, error)

	// DeleteOldMetrics deletes metrics older than a certain time
	DeleteOldMetrics(ctx context.Context, daysOld int) error

	// GetAggregatedMetrics retrieves aggregated metrics for a time range
	GetAggregatedMetrics(ctx context.Context, clusterID string, daysBack int) (*entity.ClusterMetrics, error)
}

// ScalingEventRepository defines the interface for scaling event operations
type ScalingEventRepository interface {
	// Create creates a new scaling event
	Create(ctx context.Context, event *entity.ScalingEvent) error

	// GetByID retrieves a scaling event by ID
	GetByID(ctx context.Context, id string) (*entity.ScalingEvent, error)

	// GetByCluster retrieves all scaling events for a cluster
	GetByCluster(ctx context.Context, clusterID string, limit int) ([]*entity.ScalingEvent, error)

	// GetByStatus retrieves scaling events by status
	GetByStatus(ctx context.Context, status entity.ScalingEventStatus, limit int) ([]*entity.ScalingEvent, error)

	// Update updates a scaling event
	Update(ctx context.Context, event *entity.ScalingEvent) error

	// Delete deletes a scaling event
	Delete(ctx context.Context, id string) error

	// GetLatestByCluster retrieves the latest scaling event for a cluster
	GetLatestByCluster(ctx context.Context, clusterID string) (*entity.ScalingEvent, error)
}
