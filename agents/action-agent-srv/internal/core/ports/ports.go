package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

type ActionRepository interface {
	Save(ctx context.Context, req *domain.ActionRequest) error
	Update(ctx context.Context, req *domain.ActionRequest) error
	List(ctx context.Context, clusterID string, limit int) ([]*domain.ActionRequest, error)
	Get(ctx context.Context, id string) (*domain.ActionRequest, error)
}

type OutcomePublisher interface {
	Publish(ctx context.Context, outcome *domain.ActionOutcome) error
	Close()
}

type KubernetesExecutor interface {
	ScaleDeployment(ctx context.Context, namespace, name string, replicas int32) error
	RestartPod(ctx context.Context, namespace, name string) error
	CordonNode(ctx context.Context, name string) error
	UncordonNode(ctx context.Context, name string) error
	DrainNode(ctx context.Context, name string) error
	RollbackDeployment(ctx context.Context, namespace, name string) error
}

// Planner previews a change without making it (dry run), so a person can see
// what an approval would do.
type Planner interface {
	PlanDrain(ctx context.Context, name string) (*domain.DrainPlan, error)
	PlanRollback(ctx context.Context, namespace, name string) (*domain.RollbackPlan, error)
}
