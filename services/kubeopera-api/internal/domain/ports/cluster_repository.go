package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type ClusterRepository interface {
	Create(ctx context.Context, cluster *models.Cluster) error
	FindAll(ctx context.Context) ([]*models.Cluster, error)
	FindByID(ctx context.Context, id string) (*models.Cluster, error)
	// FindByClusterUID returns (nil, nil) when no row matches -- "not found"
	// is a normal, expected outcome here (first-ever registration), not an
	// error condition callers need to unwrap.
	FindByClusterUID(ctx context.Context, clusterUID string) (*models.Cluster, error)
	Delete(ctx context.Context, id string) error
	// UpdateStatus keeps a connected/provisioned cluster's status/message in
	// sync with its HostCluster CR -- sync-on-read (called from List/Get),
	// the same pattern AppService.getAppSynced already established for
	// apps, rather than a new background poller.
	UpdateStatus(ctx context.Context, id, status, message string) error
}
