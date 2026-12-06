package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// BuildRepository persists Build records. Every method except the
// webhook-correlation lookup (added in a later stage, once build_configs
// exists) is tenant-scoped -- mirrors cicd-gateway's PipelineRepository
// shape exactly, including "not found, not a 403" semantics when a build
// exists but belongs to another tenant, so a caller never learns whether a
// build id merely doesn't exist or belongs to someone else.
type BuildRepository interface {
	Create(ctx context.Context, b *domain.Build) error
	Get(ctx context.Context, tenantID, id string) (*domain.Build, error)
	// GetUnscoped is for internal use only (the Kaniko job-status poller
	// resolving a build by job name, before tenant context is available)
	GetUnscoped(ctx context.Context, id string) (*domain.Build, error)
	List(ctx context.Context, tenantID, appID string, limit int) ([]*domain.Build, error)
	UpdateStatus(ctx context.Context, id string, status domain.BuildStatus, imageRef, errMsg string) error
	SetJobName(ctx context.Context, id, jobName string) error
	// SetPipelineRunID records the cicd-gateway PipelineRun the background
	// reporter created for this build, once created -- lets GetBuild expose
	// a "view in pipeline" link.
	SetPipelineRunID(ctx context.Context, id, pipelineRunID string) error
	// SetCommit records the commit a build actually checked out.
	SetCommit(ctx context.Context, id, commit string) error
	// ListWithPipelineRun returns builds across all tenants that have a
	// cicd-gateway run and were created after since -- internal use only
	// (the stuck-run reconciler).
	ListWithPipelineRun(ctx context.Context, since time.Time) ([]*domain.Build, error)
}
