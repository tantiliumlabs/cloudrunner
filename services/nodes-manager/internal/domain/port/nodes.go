package port

import (
	"context"
	"errors"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Errors node adapters map Kubernetes answers onto.
var (
	// ErrEvictionBlocked: a PodDisruptionBudget allows no disruption now
	// (HTTP 429). Retry later.
	ErrEvictionBlocked = errors.New("eviction blocked by a PodDisruptionBudget")
	// ErrPodGone: the pod no longer exists.
	ErrPodGone = errors.New("pod no longer exists")
	// ErrNodeNotFound: no such node.
	ErrNodeNotFound = errors.New("node not found")
)

// NodeOps is what draining needs from a cluster's Kubernetes API.
type NodeOps interface {
	PlanDrain(ctx context.Context, node string) (*entity.DrainFacts, error)
	Cordon(ctx context.Context, node string, on bool) error
	Evict(ctx context.Context, namespace, name string, graceSeconds *int64) error
	PodGone(ctx context.Context, namespace, name, node string) (bool, error)
	ReadyNodes(ctx context.Context) (map[string]bool, error)
}
