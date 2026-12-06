package handler

import "github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"

// CreateBuildRequest is the request body for POST /api/v1/builds.
// TenantID is force-set server-side by kubeopera-api's BuildHandler
// before this ever reaches build-service -- never trust a value sent in
// this field from anywhere else.
type CreateBuildRequest struct {
	TenantID       string `json:"tenant_id"`
	AppID          string `json:"app_id"`
	CloudSpaceID   string `json:"cloud_space_id"`
	Repository     string `json:"repository"`
	Branch         string `json:"branch"`
	Commit         string `json:"commit"`
	DockerfilePath string `json:"dockerfile_path"`
	BuildContext   string `json:"build_context"`
	// GitToken is a tenant-supplied credential for cloning a private repo.
	// Never persisted -- see BuildService.CreateBuild's comment.
	GitToken string `json:"git_token,omitempty"`
	// PipelineID, when set, is the cicd-gateway Pipeline this build should
	// report its progress into (see BuildService.reportPipelineProgress).
	// Empty is valid and means "don't report" -- matches every build
	// created before this field existed.
	PipelineID string `json:"pipeline_id,omitempty"`
}

// CreateBuildConfigRequest is the request body for POST
// /api/v1/build-configs -- registers a repository+branch for
// webhook-triggered auto-rebuild. TenantID is force-set server-side, same
// as CreateBuildRequest.
type CreateBuildConfigRequest struct {
	TenantID       string `json:"tenant_id"`
	AppID          string `json:"app_id"`
	CloudSpaceID   string `json:"cloud_space_id"`
	Repository     string `json:"repository"`
	Branch         string `json:"branch"`
	DockerfilePath string `json:"dockerfile_path"`
	BuildContext   string `json:"build_context"`
	// GitToken, when set, is stored as a persistent per-config Secret
	// (unlike CreateBuildRequest's ephemeral, one-use token) so every
	// future webhook-triggered rebuild of a private repo can reuse it.
	// Never persisted in Postgres -- see RegisterBuildConfig's comment.
	GitToken string `json:"git_token,omitempty"`
	// PipelineID, when set, is carried onto every future build created
	// from this config -- see RegisterBuildConfig's comment.
	PipelineID string `json:"pipeline_id,omitempty"`
}

// BuildConfigResponse embeds a BuildConfig plus a derived
// has_git_credentials flag -- the actual secret name is never returned
// to the client (domain.BuildConfig.GitSecretName is json:"-").
type BuildConfigResponse struct {
	*domain.BuildConfig
	HasGitCredentials bool `json:"has_git_credentials"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}
