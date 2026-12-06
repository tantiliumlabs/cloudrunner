package repository

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// NodeRepository defines the interface for node data operations
type NodeRepository interface {
	// Create creates a new node
	Create(ctx context.Context, node *entity.Node) error

	// GetByID retrieves a node by ID
	GetByID(ctx context.Context, id string) (*entity.Node, error)

	// GetByName retrieves a node by name
	GetByName(ctx context.Context, name string) (*entity.Node, error)

	// GetByInstanceID retrieves a node by cloud instance ID
	GetByInstanceID(ctx context.Context, instanceID string) (*entity.Node, error)

	// GetAll retrieves all nodes
	GetAll(ctx context.Context) ([]*entity.Node, error)

	// GetByState retrieves nodes by state
	GetByState(ctx context.Context, state entity.NodeState) ([]*entity.Node, error)

	// GetByCloudProvider retrieves nodes by cloud provider
	GetByCloudProvider(ctx context.Context, provider entity.CloudProvider) ([]*entity.Node, error)

	// Update updates an existing node
	Update(ctx context.Context, node *entity.Node) error

	// Delete deletes a node
	Delete(ctx context.Context, id string) error

	// SaveMetrics saves node metrics
	SaveMetrics(ctx context.Context, metrics *entity.NodeMetrics) error

	// GetMetrics retrieves the latest metrics for a node
	GetMetrics(ctx context.Context, nodeID string) (*entity.NodeMetrics, error)

	// GetMetricsHistory retrieves historical metrics for a node
	GetMetricsHistory(ctx context.Context, nodeID string, limit int) ([]*entity.NodeMetrics, error)

	// Count returns the total number of nodes
	Count(ctx context.Context) (int, error)

	// CountByState returns the number of nodes in a specific state
	CountByState(ctx context.Context, state entity.NodeState) (int, error)
}
