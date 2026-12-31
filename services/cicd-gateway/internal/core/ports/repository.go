package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// PipelineRepository persists and retrieves Pipeline entities. Every
// tenant-facing method takes tenantID and enforces it in the query itself
// (not just at the service layer) so a pipeline belonging to another
// tenant is indistinguishable from a nonexistent one -- never a 403 that
// would confirm its existence.
type PipelineRepository interface {
	CreatePipeline(ctx context.Context, p *domain.Pipeline) error
	UpdatePipeline(ctx context.Context, p *domain.Pipeline) error
	GetPipeline(ctx context.Context, tenantID, id string) (*domain.Pipeline, error)
	// GetPipelineUnscoped resolves a pipeline by ID alone, with no tenant
	// check -- used only by PipelineTokenAuth, where the caller is a
	// tenant's own external CI system authenticating with a per-pipeline
	// report token, not a KubeOpera session, so there is no tenant_id to
	// check against at that call site (the token itself is the proof of
	// authorization).
	GetPipelineUnscoped(ctx context.Context, id string) (*domain.Pipeline, error)
	// FindPipelineByRepository returns (nil, nil), not an error, when no
	// pipeline is registered for that repository. Deliberately unscoped by
	// tenant: the caller is an incoming GitHub/GitLab webhook, which has no
	// tenant identity at all, only a repository path.
	FindPipelineByRepository(ctx context.Context, repository string) (*domain.Pipeline, error)
	// ListPipelinesByRepository returns every pipeline (any tenant, with
	// environments) registered for repository -- engine=argo webhook
	// matching tries each one's own secret, so several pipelines can
	// safely share a repository.
	ListPipelinesByRepository(ctx context.Context, repository string) ([]*domain.Pipeline, error)
	ListPipelines(ctx context.Context, tenantID, clusterID string, page, limit int) ([]*domain.Pipeline, error)
	DeletePipeline(ctx context.Context, tenantID, id string) error
	// ReplaceEnvironments swaps a pipeline's whole environment list
	// (positions are taken from slice order).
	ReplaceEnvironments(ctx context.Context, pipelineID string, envs []domain.PipelineEnvironment) error

	CreateRun(ctx context.Context, r *domain.PipelineRun) error
	GetRun(ctx context.Context, id string) (*domain.PipelineRun, error)
	// FindRunByCommit returns (nil, nil), not an error, when no run exists
	// yet for that pipeline+commit -- the caller (a tenant's own CI, via
	// GET .../runs/find) falls back to creating its own run in that case.
	FindRunByCommit(ctx context.Context, pipelineID, commit string) (*domain.PipelineRun, error)
	ListRunsByPipeline(ctx context.Context, pipelineID string, limit int) ([]*domain.PipelineRun, error)
	// LatestRuns returns the newest run (with stages) of each of
	// pipelineIDs that has one, in a single query.
	LatestRuns(ctx context.Context, pipelineIDs []string) ([]*domain.PipelineRun, error)
	// ListRunsByCommit returns every run, newest first, of the tenant's
	// pipelines for repository at commit.
	ListRunsByCommit(ctx context.Context, tenantID, repository, commit string) ([]*domain.PipelineRun, error)
	// UpdateRun applies a status/stage report; zero-valued fields of
	// update are left unchanged.
	UpdateRun(ctx context.Context, id string, update domain.RunUpdate) error
	CreateApproval(ctx context.Context, a *domain.StageApproval) error
	// ListPendingApprovals returns every approval stage currently awaiting
	// a decision, with the timeout configured for its environment.
	ListPendingApprovals(ctx context.Context) ([]PendingApproval, error)
	GetTenantRunSummary(ctx context.Context, tenantID string) (*domain.RunSummary, error)
	GetPipelineRunSummary(ctx context.Context, pipelineID string) (*domain.RunSummary, error)
}

// PendingApproval is one approval gate waiting on a human.
type PendingApproval struct {
	RunID        string
	PipelineID   string
	TenantID     string
	Environment  string
	WaitingSince time.Time
	TimeoutHours int
}
