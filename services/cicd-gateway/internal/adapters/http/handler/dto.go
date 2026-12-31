package handler

import (
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// CreatePipelineRequest is the request body for POST /api/v1/pipelines.
// TenantID is trusted verbatim -- this route sits behind APIKeyAuth, whose
// only legitimate caller is kubeopera-api, which has already resolved the
// tenant from the request's own JWT before ever reaching here. A browser
// never calls this route directly.
type CreatePipelineRequest struct {
	TenantID      string             `json:"tenant_id"`
	ClusterID     string             `json:"cluster_id"`
	Name          string             `json:"name"`
	Repository    string             `json:"repository"`
	Branch        string             `json:"branch"`
	Provider      domain.GitProvider `json:"provider"`
	TriggerEvents []string           `json:"trigger_events"`

	// engine=argo only.
	Engine            domain.Engine                `json:"engine"`
	Branches          []string                     `json:"branches"`
	Paths             []string                     `json:"paths"`
	DockerfilePath    string                       `json:"dockerfile_path"`
	BuildContext      string                       `json:"build_context"`
	TestImage         string                       `json:"test_image"`
	TestCommand       string                       `json:"test_command"`
	ScanSeverity      string                       `json:"scan_severity"`
	ScanIgnoreUnfixed *bool                        `json:"scan_ignore_unfixed"`
	SignImage         bool                         `json:"sign_image"`
	Environments      []domain.PipelineEnvironment `json:"environments"`
}

// CreatePipelineResponse embeds the created Pipeline plus its one-time
// plaintext secret: report_token (engine=external, for the tenant's own CI
// to report runs) or webhook_secret (engine=argo, to configure on the
// repository's push webhook). Neither is ever returned again.
type CreatePipelineResponse struct {
	*domain.Pipeline
	ReportToken   string `json:"report_token,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

// UpdatePipelineRequest is the request body for PATCH /api/v1/pipelines/{id}.
// Absent fields are left unchanged.
type UpdatePipelineRequest struct {
	TenantID   string              `json:"tenant_id"`
	Name       *string             `json:"name"`
	Repository *string             `json:"repository"`
	Branch     *string             `json:"branch"`
	Provider   *domain.GitProvider `json:"provider"`

	// engine=argo only.
	Branches          *[]string                     `json:"branches"`
	Paths             *[]string                     `json:"paths"`
	TriggerEvents     *[]string                     `json:"trigger_events"`
	DockerfilePath    *string                       `json:"dockerfile_path"`
	BuildContext      *string                       `json:"build_context"`
	TestImage         *string                       `json:"test_image"`
	TestCommand       *string                       `json:"test_command"`
	ScanSeverity      *string                       `json:"scan_severity"`
	ScanIgnoreUnfixed *bool                         `json:"scan_ignore_unfixed"`
	SignImage         *bool                         `json:"sign_image"`
	Environments      *[]domain.PipelineEnvironment `json:"environments"`
}

// ActorRequest carries the tenant and acting user for run-control calls --
// resolved by kubeopera-api from the caller's JWT, never from a browser.
type ActorRequest struct {
	TenantID    string `json:"tenant_id"`
	ActorUserID string `json:"actor_user_id"`
	ActorEmail  string `json:"actor_email"`
	Comment     string `json:"comment"`
	Branch      string `json:"branch"`
	Commit      string `json:"commit"`
}

// CreateRunRequest is the request body for POST /api/v1/pipelines/{id}/runs
// -- a tenant's own CI creating and owning a run directly, authenticated
// via X-Pipeline-Token (see PipelineTokenAuthByPipelineID), not tenant_id.
type CreateRunRequest struct {
	Commit      string             `json:"commit"`
	Branch      string             `json:"branch"`
	Author      string             `json:"author"`
	Message     string             `json:"message"`
	TriggerType domain.TriggerType `json:"trigger_type"`
}

// UpdateRunRequest is the request body for PATCH /api/v1/runs/{runId}.
type UpdateRunRequest struct {
	Status domain.RunStatus  `json:"status"`
	Stages []domain.StageRun `json:"stages,omitempty"`

	// Reported by build-service for engine=argo runs.
	Commit       string `json:"commit,omitempty"`
	Author       string `json:"author,omitempty"`
	Message      string `json:"message,omitempty"`
	WorkflowName string `json:"workflow_name,omitempty"`
	ImageRef     string `json:"image_ref,omitempty"`
	ImageDigest  string `json:"image_digest,omitempty"`
	StatusReason string `json:"status_reason,omitempty"`
	// FinishedAt backdates a late terminal report (see domain.RunUpdate).
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ErrorResponse is the standard error envelope.
type ErrorResponse struct {
	Error string `json:"error"`
}
