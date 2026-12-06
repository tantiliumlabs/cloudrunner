package services

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// DeploymentService reads an app's real rollout history straight from its
// tenant vCluster (KubernetesService.ListDeploymentRevisions -- the
// Deployment's own ReplicaSets), rather than a separate Postgres table.
// Kubernetes is already the authoritative record of what actually rolled
// out and when; a parallel DB copy could only drift from it.
type DeploymentService struct {
	k8sService ports.KubernetesService
}

func NewDeploymentService(k8sService ports.KubernetesService) *DeploymentService {
	return &DeploymentService{k8sService: k8sService}
}

// ListRevisions returns app's rollout history, newest first.
func (s *DeploymentService) ListRevisions(ctx context.Context, app *models.App) ([]ports.DeploymentRevision, error) {
	// Jobs have no ReplicaSets to read history from; their release history
	// comes from deploy events instead (background services plan, BS-B3).
	if app.EffectiveKind().IsBatch() {
		return []ports.DeploymentRevision{}, nil
	}
	return s.k8sService.ListDeploymentRevisions(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
}

// GetRevision finds one specific revision within app's history -- used by
// GetDeployment (read one row) and Rollback (resolve the target state to
// roll back to).
func (s *DeploymentService) GetRevision(ctx context.Context, app *models.App, revision int) (*ports.DeploymentRevision, error) {
	revisions, err := s.ListRevisions(ctx, app)
	if err != nil {
		return nil, err
	}
	for i := range revisions {
		if revisions[i].Revision == revision {
			return &revisions[i], nil
		}
	}
	return nil, pkgerrors.NewNotFoundError("revision not found")
}
