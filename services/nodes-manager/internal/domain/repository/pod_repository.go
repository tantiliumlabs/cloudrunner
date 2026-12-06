package repository

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// PodRepository defines the interface for pod data operations
type PodRepository interface {
	// Create creates a new pod
	Create(ctx context.Context, pod *entity.Pod) error

	// GetByID retrieves a pod by ID
	GetByID(ctx context.Context, id string) (*entity.Pod, error)

	// GetByName retrieves a pod by name and namespace
	GetByName(ctx context.Context, name, namespace string) (*entity.Pod, error)

	// GetAll retrieves all pods
	GetAll(ctx context.Context) ([]*entity.Pod, error)

	// GetByNamespace retrieves pods by namespace
	GetByNamespace(ctx context.Context, namespace string) ([]*entity.Pod, error)

	// GetByNode retrieves pods scheduled on a specific node
	GetByNode(ctx context.Context, nodeName string) ([]*entity.Pod, error)

	// GetByStatus retrieves pods by status
	GetByStatus(ctx context.Context, status entity.PodStatus) ([]*entity.Pod, error)

	// GetPending retrieves all pending pods
	GetPending(ctx context.Context) ([]*entity.Pod, error)

	// Update updates an existing pod
	Update(ctx context.Context, pod *entity.Pod) error

	// Delete deletes a pod
	Delete(ctx context.Context, id string) error

	// DeleteByNamespace deletes all pods in a namespace
	DeleteByNamespace(ctx context.Context, namespace string) error

	// Count returns the total number of pods
	Count(ctx context.Context) (int, error)

	// CountByNamespace returns the number of pods in a namespace
	CountByNamespace(ctx context.Context, namespace string) (int, error)

	// CountByStatus returns the number of pods in a specific status
	CountByStatus(ctx context.Context, status entity.PodStatus) (int, error)

	// UpdateNodeName updates the node name for a pod
	UpdateNodeName(ctx context.Context, podID, nodeName string) error
}
