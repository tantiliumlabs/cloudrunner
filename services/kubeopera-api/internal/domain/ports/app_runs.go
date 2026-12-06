package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// AppRunFilter selects an app's runs, newest first.
type AppRunFilter struct {
	TenantID string
	AppID    string
	Status   string // empty for all
	Limit    int
}

// AppRunRepository keeps run history. A run with FinishedAt set never changes.
type AppRunRepository interface {
	// Upsert saves a run unless it has already finished. finishedNow is true
	// only for the one call that recorded the end of the run, so anything
	// triggered by it happens once, across restarts and replicas.
	Upsert(ctx context.Context, run *models.AppRun) (finishedNow bool, err error)
	Find(ctx context.Context, tenantID, appID, runID string) (*models.AppRun, error)
	List(ctx context.Context, filter AppRunFilter) ([]*models.AppRun, error)
}

// RunUsageReader reads the runs that were going during a period, for metering.
// A run that hasn't finished counts as going.
type RunUsageReader interface {
	RunsDuring(ctx context.Context, appIDs []string, from, to time.Time) ([]*models.AppRun, error)
}

// JobRunner starts, stops and lists a job app's runs where they execute.
type JobRunner interface {
	// ListRuns reports every Job Kubernetes still has for the app.
	ListRuns(ctx context.Context, app *models.App) ([]*models.AppRun, error)
	// StartRun starts a run from the app's live template. nil, nil means the
	// template doesn't exist yet.
	StartRun(ctx context.Context, app *models.App, triggeredBy string) (*models.AppRun, error)
	// CancelRun stops a run by deleting its Job.
	CancelRun(ctx context.Context, app *models.App, jobName string) error
	// SuspendRun stops a run but keeps its Job, for a Job that Flux owns:
	// Flux recreates a deleted one and the run starts again.
	SuspendRun(ctx context.Context, app *models.App, jobName string) error
	// RunPods names a run's pods, oldest attempt first.
	RunPods(ctx context.Context, app *models.App, jobName string) ([]string, error)
}

// AppHostNamespaces finds an app's vCluster namespace on the host cluster,
// the dimension app signals are scoped by.
type AppHostNamespaces interface {
	HostNamespace(ctx context.Context, app *models.App) (string, error)
}
