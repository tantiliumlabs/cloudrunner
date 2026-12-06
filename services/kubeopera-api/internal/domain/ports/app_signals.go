package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// AppPodSnapshot is one look at a running app's pods.
type AppPodSnapshot struct {
	// HostNamespace is the app's vCluster namespace on the host cluster.
	HostNamespace string
	Desired       int
	Pods          []models.PodState
}

// AppPodSource reads an app's pods from wherever it runs.
type AppPodSource interface {
	AppPods(ctx context.Context, app *models.App) (*AppPodSnapshot, error)
}

// AppSignalPublisher announces app health changes on the message bus
// (routing key app.signal). Fire-and-forget, like DeployEventPublisher.
type AppSignalPublisher interface {
	PublishSignal(ctx context.Context, s *models.AppSignal)
}
