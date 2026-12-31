package domain

import "time"

// GitProvider identifies the source code host.
type GitProvider string

// RunStatus is the lifecycle state of a pipeline run.
type RunStatus string

// TriggerType indicates what caused a pipeline run.
type TriggerType string

const (
	ProviderGitHub GitProvider = "github"
	ProviderGitLab GitProvider = "gitlab"

	StatusQueued    RunStatus = "queued"
	StatusRunning   RunStatus = "running"
	StatusSuccess   RunStatus = "success"
	StatusFailed    RunStatus = "failed"
	StatusCancelled RunStatus = "cancelled"
	// StatusAwaitingApproval: an engine=argo run (or one of its approval
	// stages) is paused at a manual approval gate before an environment.
	StatusAwaitingApproval RunStatus = "awaiting_approval"
	// StatusSkipped: a stage that never ran (e.g. a sign step that's off,
	// or everything after a failure). Stage-level only.
	StatusSkipped RunStatus = "skipped"

	TriggerPush     TriggerType = "push"
	TriggerPR       TriggerType = "pull_request"
	TriggerTag      TriggerType = "tag"
	TriggerManual   TriggerType = "manual"
	TriggerSchedule TriggerType = "schedule"
)

// Engine is who executes a pipeline's runs.
type Engine string

const (
	// EngineExternal: the tenant's own CI runs the pipeline and reports in
	// (report token / webhook-created runs) -- KubeOpera only records it.
	EngineExternal Engine = "external"
	// EngineArgo: KubeOpera runs it on Argo Workflows (build-service),
	// promoting through Environments.
	EngineArgo Engine = "argo"
)

// Stage kinds of an engine=argo run.
const (
	StageKindBuild    = "build"
	StageKindScan     = "scan"
	StageKindSign     = "sign"
	StageKindApproval = "approval"
	StageKindDeploy   = "deploy"
)

// ApprovalStageName / DeployStageName are the stage names an argo run
// reports for environment env (URL-safe: environment names are DNS
// labels).
func ApprovalStageName(env string) string { return "approve-" + env }
func DeployStageName(env string) string   { return "deploy-" + env }

// Approval decisions recorded in StageApproval.
const (
	DecisionApproved = "approved"
	DecisionRejected = "rejected"
	DecisionExpired  = "expired"
)

// Pipeline is a registered CI/CD pipeline definition linked to a repository,
// owned by exactly one tenant. TenantID is always resolved server-side from
// the caller's JWT (by kubeopera-api, the only trusted internal caller of
// this service's tenant-scoped CRUD) -- it is never accepted directly from
// a browser, so a tenant can't see or write another tenant's pipelines by
// manipulating a request body. ReportTokenHash is the sha256 of a
// per-pipeline secret handed to the tenant's own external CI so it can
// report its own run status (PipelineTokenAuth) -- the plaintext token
// exists only once, in the CreatePipeline response, and is never stored or
// returned again.
type Pipeline struct {
	ID              string      `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID        string      `bun:"tenant_id"                                json:"tenant_id"`
	ClusterID       string      `bun:"cluster_id"                               json:"cluster_id"`
	Name            string      `bun:"name"                                     json:"name"`
	Repository      string      `bun:"repository"                               json:"repository"`
	Branch          string      `bun:"branch"                                   json:"branch"`
	Provider        GitProvider `bun:"provider"                                 json:"provider"`
	TriggerEvents   []string    `bun:"trigger_events,array"                     json:"trigger_events"`
	ReportTokenHash string      `bun:"report_token_hash"                        json:"-"`
	CreatedAt       time.Time   `bun:"created_at"                               json:"created_at"`
	UpdatedAt       time.Time   `bun:"updated_at"                               json:"updated_at"`

	// engine=argo only (see Engine).
	Engine            Engine   `bun:"engine"                    json:"engine"`
	Branches          []string `bun:"branches,array"            json:"branches"`
	DockerfilePath    string   `bun:"dockerfile_path"           json:"dockerfile_path"`
	BuildContext      string   `bun:"build_context"             json:"build_context"`
	TestImage         string   `bun:"test_image"                json:"test_image"`
	TestCommand       string   `bun:"test_command"              json:"test_command"`
	ScanSeverity      string   `bun:"scan_severity"             json:"scan_severity"`
	ScanIgnoreUnfixed bool     `bun:"scan_ignore_unfixed"       json:"scan_ignore_unfixed"`
	SignImage         bool     `bun:"sign_image"                json:"sign_image"`
	// Paths limits push triggers to commits that change a matching file
	// (repository-relative globs, "**" spans directories), so one
	// monorepo can carry a pipeline per service. Empty = every push.
	Paths []string `bun:"paths,array" json:"paths"`
	// ImageRepo: platform pipelines only, the image's own repository
	// (e.g. ghcr.io/example/auth-service).
	ImageRepo string `bun:"image_repo" json:"image_repo,omitempty"`
	// BuildArgs (Docker build arguments) and TagSuffix (image tag
	// "<commit>-<suffix>"): platform pipelines only. Build arguments end up
	// in image layers and API responses, so they must never hold secrets.
	BuildArgs        map[string]string `bun:"build_args,type:jsonb" json:"build_args,omitempty"`
	TagSuffix        string            `bun:"tag_suffix" json:"tag_suffix,omitempty"`
	WebhookSecretEnc []byte            `bun:"webhook_secret_enc"        json:"-"`
	// Environments is ordered by Position.
	Environments []PipelineEnvironment `bun:"rel:has-many,join:id=pipeline_id" json:"environments,omitempty"`
}

// TriggersOnBranch reports whether a push to branch should start a run.
func (p *Pipeline) TriggersOnBranch(branch string) bool {
	if len(p.Branches) == 0 {
		return branch == p.Branch
	}
	for _, b := range p.Branches {
		if b == branch {
			return true
		}
	}
	return false
}

// Environment returns the environment named name, or nil.
func (p *Pipeline) Environment(name string) *PipelineEnvironment {
	for i := range p.Environments {
		if p.Environments[i].Name == name {
			return &p.Environments[i]
		}
	}
	return nil
}

// PipelineEnvironment is one promotion target of an engine=argo pipeline:
// an existing app (AppID) in one of the tenant's vClusters (CloudSpaceID +
// TenantCRName). kubeopera-api validates that the app belongs to the
// pipeline's tenant before it ever gets here.
type PipelineEnvironment struct {
	ID                   string   `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	PipelineID           string   `bun:"pipeline_id"                               json:"pipeline_id"`
	Position             int      `bun:"position"                                  json:"position"`
	Name                 string   `bun:"name"                                      json:"name"`
	CloudSpaceID         string   `bun:"cloud_space_id"                            json:"cloud_space_id"`
	TenantCRName         string   `bun:"tenant_cr_name"                            json:"tenant_cr_name"`
	AppID                string   `bun:"app_id"                                    json:"app_id"`
	AppName              string   `bun:"app_name"                                  json:"app_name"`
	Namespace            string   `bun:"namespace"                                 json:"namespace"`
	RequiresApproval     bool     `bun:"requires_approval"                         json:"requires_approval"`
	ApproverUserIDs      []string `bun:"approver_user_ids,array"                   json:"approver_user_ids"`
	ApprovalTimeoutHours int      `bun:"approval_timeout_hours"                    json:"approval_timeout_hours"`

	// Target "gitops" (platform pipelines only): deploy by pinning the
	// image in a gitops kustomization file, verified on Deployment
	// Namespace/Deployment. Empty = a tenant app (AppID, CloudSpaceID).
	Target           string `bun:"target"            json:"target,omitempty"`
	GitopsRepository string `bun:"gitops_repository" json:"gitops_repository,omitempty"`
	GitopsBranch     string `bun:"gitops_branch"     json:"gitops_branch,omitempty"`
	GitopsPath       string `bun:"gitops_path"       json:"gitops_path,omitempty"`
	ImageName        string `bun:"image_name"        json:"image_name,omitempty"`
	Deployment       string `bun:"deployment"        json:"deployment,omitempty"`
}

// EnvironmentTargetGitops marks a platform environment deployed by gitops pin.
const EnvironmentTargetGitops = "gitops"

// IsGitops reports whether the environment deploys by gitops pin.
func (e *PipelineEnvironment) IsGitops() bool { return e.Target == EnvironmentTargetGitops }

// CanApprove reports whether userID may decide this environment's gate --
// anyone in the tenant when no approvers are configured.
func (e *PipelineEnvironment) CanApprove(userID string) bool {
	if len(e.ApproverUserIDs) == 0 {
		return true
	}
	for _, id := range e.ApproverUserIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// StageApproval is one recorded approval-gate decision (append-only).
type StageApproval struct {
	ID            string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	PipelineRunID string    `bun:"pipeline_run_id"                           json:"pipeline_run_id"`
	Environment   string    `bun:"environment"                               json:"environment"`
	Decision      string    `bun:"decision"                                  json:"decision"`
	ActorUserID   string    `bun:"actor_user_id"                             json:"actor_user_id"`
	ActorEmail    string    `bun:"actor_email"                               json:"actor_email"`
	Comment       string    `bun:"comment"                                   json:"comment"`
	CreatedAt     time.Time `bun:"created_at"                                json:"created_at"`
}

// PipelineRun is one execution of a Pipeline.
type PipelineRun struct {
	ID          string      `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	PipelineID  string      `bun:"pipeline_id"                               json:"pipeline_id"`
	ClusterID   string      `bun:"cluster_id"                                json:"cluster_id"`
	Status      RunStatus   `bun:"status"                                    json:"status"`
	TriggerType TriggerType `bun:"trigger_type"                              json:"trigger_type"`
	Commit      string      `bun:"commit"                                    json:"commit"`
	Branch      string      `bun:"branch"                                    json:"branch"`
	Author      string      `bun:"author"                                    json:"author"`
	Message     string      `bun:"message"                                   json:"message"`
	StartedAt   time.Time   `bun:"started_at"                                json:"started_at"`
	FinishedAt  *time.Time  `bun:"finished_at"                               json:"finished_at,omitempty"`
	DurationSec *int        `bun:"duration_secs"                             json:"duration_secs,omitempty"`
	Stages      []StageRun  `bun:"rel:has-many,join:id=pipeline_run_id"      json:"stages,omitempty"`
	CreatedAt   time.Time   `bun:"created_at"                                json:"created_at"`

	// engine=argo only.
	WorkflowName string          `bun:"workflow_name"                        json:"workflow_name,omitempty"`
	ImageRef     string          `bun:"image_ref"                            json:"image_ref,omitempty"`
	ImageDigest  string          `bun:"image_digest"                         json:"image_digest,omitempty"`
	TriggeredBy  string          `bun:"triggered_by"                         json:"triggered_by,omitempty"`
	StatusReason string          `bun:"status_reason"                        json:"status_reason,omitempty"`
	Approvals    []StageApproval `bun:"rel:has-many,join:id=pipeline_run_id" json:"approvals,omitempty"`
}

// IsTerminal reports whether the run has finished.
func (r *PipelineRun) IsTerminal() bool {
	return r.Status == StatusSuccess || r.Status == StatusFailed || r.Status == StatusCancelled
}

// Stage returns the stage named name, or nil.
func (r *PipelineRun) Stage(name string) *StageRun {
	for i := range r.Stages {
		if r.Stages[i].Name == name {
			return &r.Stages[i]
		}
	}
	return nil
}

// StageRun is one stage within a PipelineRun.
type StageRun struct {
	ID            string     `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	PipelineRunID string     `bun:"pipeline_run_id"                           json:"pipeline_run_id"`
	Name          string     `bun:"name"                                      json:"name"`
	Status        RunStatus  `bun:"status"                                    json:"status"`
	StartedAt     *time.Time `bun:"started_at"                                json:"started_at,omitempty"`
	FinishedAt    *time.Time `bun:"finished_at"                               json:"finished_at,omitempty"`
	// LogURL is a deep link to the real source of truth (e.g. a GitHub
	// Actions run) -- deliberately not a place to store full log text.
	LogURL string `bun:"log_url" json:"log_url,omitempty"`
	// ErrorMessage/LogExcerpt/ExitCode give enough for at-a-glance triage
	// without duplicating full logs into Postgres. LogExcerpt should stay
	// short (the last ~20 lines or the specific failing assertion), not a
	// full log dump.
	ErrorMessage *string `bun:"error_message" json:"error_message,omitempty"`
	LogExcerpt   *string `bun:"log_excerpt"   json:"log_excerpt,omitempty"`
	ExitCode     *int    `bun:"exit_code"     json:"exit_code,omitempty"`
	// engine=argo only: display order, stage kind (StageKind*) and the
	// pipeline environment an approval/deploy stage belongs to.
	Position    int    `bun:"position"    json:"position"`
	Kind        string `bun:"kind"        json:"kind,omitempty"`
	Environment string `bun:"environment" json:"environment,omitempty"`
}

// RunUpdate is one status report for a run (PATCH /runs/{id}) -- from a
// tenant's external CI, or from build-service mirroring an Argo Workflow.
// Empty fields are left unchanged.
type RunUpdate struct {
	Status       RunStatus
	Stages       []StageRun
	Commit       string
	Author       string
	Message      string
	WorkflowName string
	ImageRef     string
	ImageDigest  string
	StatusReason string
	// FinishedAt is when the run really ended, for a reporter that learns
	// of a terminal status late (build-service's stuck-run reconciler).
	// Only used on the transition into a terminal status; nil means now.
	FinishedAt *time.Time
}

// RunSummary aggregates pipeline run statistics across a tenant's own
// pipelines (never across tenants).
type RunSummary struct {
	TenantID    string  `json:"tenant_id"`
	TotalRuns   int     `json:"total_runs"`
	Successful  int     `json:"successful"`
	Failed      int     `json:"failed"`
	Running     int     `json:"running"`
	SuccessRate float64 `json:"success_rate"`
	AvgDuration float64 `json:"avg_duration_secs"`
}
