package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// BuildConfigRepository persists BuildConfig records. FindByRepository is
// deliberately unscoped -- a webhook has no tenant context at all, only a
// repository path -- mirroring cicd-gateway's FindPipelineByRepository
// exactly.
type BuildConfigRepository interface {
	CreateBuildConfig(ctx context.Context, cfg *domain.BuildConfig) error
	FindBuildConfigByRepository(ctx context.Context, repository, branch string) (*domain.BuildConfig, error)
	GetBuildConfig(ctx context.Context, tenantID, id string) (*domain.BuildConfig, error)
	ListBuildConfigs(ctx context.Context, tenantID string) ([]*domain.BuildConfig, error)
	DeleteBuildConfig(ctx context.Context, tenantID, id string) error
	// SetBuildConfigGitSecret records the name (never the credential
	// itself) of the persistent Secret backing this config's private-repo
	// access.
	SetBuildConfigGitSecret(ctx context.Context, id, secretName string) error
	// UpdateBuildConfigRegistration refreshes an already-registered config's
	// app/cloud-space/build details and Pipeline link on a repeat
	// registration call -- see RegisterBuildConfig's idempotent path for
	// why this is needed even though the config itself already exists.
	UpdateBuildConfigRegistration(ctx context.Context, id, appID, cloudSpaceID, dockerfilePath, buildContext, pipelineID string) error
}
