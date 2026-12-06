package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

// HealingAction carries the details needed to execute a remediation.
type HealingAction struct {
	Type       domain.ActionType
	ClusterID  string
	Namespace  string
	TargetKind string // Pod | Node | Deployment
	TargetName string
}

// Healer executes Kubernetes self-healing actions.
type Healer interface {
	Execute(ctx context.Context, action HealingAction) error
}
