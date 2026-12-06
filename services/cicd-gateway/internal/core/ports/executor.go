package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// RunExecutor executes engine=argo pipeline runs -- implemented by
// build-service, which submits and drives the Argo Workflow. This service
// only ever records runs and tells the executor what to do; it never
// touches a cluster itself.
type RunExecutor interface {
	// StartRun begins executing run (already persisted, status queued)
	// for pipeline. run.Commit may be empty (manual trigger): the executor
	// resolves the branch head itself.
	StartRun(ctx context.Context, pipeline *domain.Pipeline, run *domain.PipelineRun) error
	// ResumeRun releases the approval gate in front of environment env.
	ResumeRun(ctx context.Context, runID, env string) error
	// StopRun ends a run at its current gate (rejection, expiry) -- it
	// finishes as failed.
	StopRun(ctx context.Context, runID, reason string) error
	// CancelRun terminates a run wherever it is.
	CancelRun(ctx context.Context, runID string) error
}
