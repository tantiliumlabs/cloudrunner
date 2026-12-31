// Package port holds the interfaces the node management use cases depend
// on. Adapters implement them per cloud provider.
package port

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// ClusterScope says which cluster (and where) a node group call is for.
type ClusterScope struct {
	ClusterID   string
	ClusterName string // the name node groups are tagged with
	Provider    string // aws | gcp | azure
	Region      string
	// APIServer is the address the cluster is reached at. Managed
	// Kubernetes (AKS, GKE) is matched by it, not by name. Empty for the
	// cluster this service runs in, which it reaches by an inside address.
	APIServer string
}

// NodeGroupProvider is one cloud's node groups (AWS Auto Scaling groups,
// GCP managed instance groups, Azure VM scale sets).
type NodeGroupProvider interface {
	Provider() string
	List(ctx context.Context, scope ClusterScope) ([]entity.NodeGroup, error)
	// Get includes instances and recent activity.
	Get(ctx context.Context, scope ClusterScope, id string) (*entity.NodeGroup, error)
	SetSize(ctx context.Context, scope ClusterScope, id string, change entity.SizeChange) error
	// ReplaceInstance terminates one instance of the group and keeps the
	// group's desired size, so the cloud launches a replacement.
	ReplaceInstance(ctx context.Context, scope ClusterScope, id, instanceID string) error
	// RemoveInstance terminates one instance and lowers the group's desired
	// size by one, so it isn't replaced.
	RemoveInstance(ctx context.Context, scope ClusterScope, id, instanceID string) error
}

// Errors providers map their SDK errors onto, so handlers can answer with
// the right status code.
var (
	ErrNodeGroupNotFound = errors.New("node group not found")
	ErrNotSupported      = errors.New("not supported for this cloud provider yet")
	ErrNotConfigured     = errors.New("cloud credentials are not configured")
	ErrForbidden         = errors.New("the cloud account does not allow this change")
	ErrConflict          = errors.New("the node group is busy with another change")
	ErrInvalid           = errors.New("invalid change")
	// ErrLocked: the group, or the field asked for, can't be changed from
	// nodes-manager (protected group, or limits owned by something else).
	ErrLocked = errors.New("this node group can't be changed here")
)

// ActionLog records audited node actions. Best-effort: the database may be
// down (nodes-manager runs without it), so callers log and carry on when
// Record fails.
type ActionLog interface {
	Record(ctx context.Context, a *entity.NodeAction) error
	Recent(ctx context.Context, cluster, target string, limit int) ([]entity.NodeAction, error)
}

// DrainStore keeps drains so they survive a restart. Best-effort like
// ActionLog: while the database is down the drain service works from
// memory.
type DrainStore interface {
	Save(ctx context.Context, d *entity.Drain) error
	Get(ctx context.Context, id string) (*entity.Drain, error) // nil, nil: none
	StartedSince(ctx context.Context, since time.Time) ([]entity.Drain, error)
	MarkInterrupted(ctx context.Context, message string, at time.Time) ([]entity.Drain, error)
}
