package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// FindByID, Update, and Delete take tenantID for scoping: a non-empty value
// restricts the operation to that tenant's own app, matching the ($n = ”
// OR tenant_id = $n) idiom FindAll already uses. Callers must pass the
// authenticated caller's own tenant ID (never a client-supplied value);
// staff/admin callers pass "" for unrestricted access.
type AppRepository interface {
	Create(ctx context.Context, app *models.App) error
	FindByID(ctx context.Context, id, tenantID string) (*models.App, error)
	FindAll(ctx context.Context, filter AppFilter) ([]*models.App, int, error)
	Update(ctx context.Context, app *models.App, tenantID string) error
	UpdateDomain(ctx context.Context, id, tenantID, domainType, businessDescription string) error
	Delete(ctx context.Context, id, tenantID string) error
}

type AppFilter struct {
	Status       string
	Cluster      string
	Search       string
	Page         int
	PerPage      int
	TenantID     string
	CloudSpaceID string
	Namespace    string
	TenantCRName string
	// Kind filters by app kind; empty means every kind.
	Kind string
	// SourceAppID lists the services that take their image from one app;
	// HasImageSource lists every service that takes its image from any app.
	SourceAppID    string
	HasImageSource bool
	// ManagedQueueID lists the queue workers using one managed queue.
	ManagedQueueID string
}

// deployments has no tenant_id column of its own — tenant scoping is
// enforced via a join through its parent app. See AppRepository for the
// tenantID convention.
type DeploymentRepository interface {
	Create(ctx context.Context, deployment *models.Deployment) error
	FindByID(ctx context.Context, id, tenantID string) (*models.Deployment, error)
	FindByAppID(ctx context.Context, appID string, filter DeploymentFilter) ([]*models.Deployment, int, error)
	FindCurrentByAppID(ctx context.Context, appID, tenantID string) (*models.Deployment, error)
	Update(ctx context.Context, deployment *models.Deployment) error
	UpdateTags(ctx context.Context, id string, tags []string) error
	UpdateNotes(ctx context.Context, id, notes, tenantID string) error
}

type DeploymentFilter struct {
	Status   string
	Strategy string
	Search   string
	Limit    int
	Offset   int
	TenantID string
}

type StrategyRepository interface {
	FindByAppID(ctx context.Context, appID string) (*models.DeploymentStrategy, error)
	Update(ctx context.Context, appID string, strategy *models.DeploymentStrategy) error
}

type UserRepository interface {
	Create(ctx context.Context, user *models.User) error
	FindByEmail(ctx context.Context, email string) (*models.User, error)
	FindByID(ctx context.Context, id string) (*models.User, error)
}
