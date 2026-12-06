package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/domain"
)

// ScaffoldJobRepository persists ScaffoldJob rows -- one per generate-
// gitops-env run.
type ScaffoldJobRepository interface {
	Create(ctx context.Context, job *domain.ScaffoldJob) error
	GetByID(ctx context.Context, id string) (*domain.ScaffoldJob, error)
	Update(ctx context.Context, job *domain.ScaffoldJob) error
}

// ScaffoldRunner drives one generate-gitops-env run as a dedicated
// batchv1.Job, mirroring cluster-provisioner's TerraformRunner shape
// (StartJob/JobStatus/Logs).
type ScaffoldRunner interface {
	StartJob(ctx context.Context, job *domain.ScaffoldJob) (jobName string, err error)
	JobStatus(ctx context.Context, jobName string) (status domain.ScaffoldStatus, message string, err error)
	// Logs is a plain synchronous full-text fetch, matching
	// cluster-provisioner's own TerraformRunner.Logs -- callers poll on an
	// interval for "live" behavior rather than a new streaming transport.
	Logs(ctx context.Context, jobName string) (string, error)
	// Cleanup removes any short-lived Secrets the job created -- called
	// once the job reaches a terminal state.
	Cleanup(ctx context.Context, jobName string) error
}
