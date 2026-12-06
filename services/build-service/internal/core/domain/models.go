package domain

import "time"

// BuildStatus is the lifecycle state of a build, mirroring the phases a
// Kaniko Job actually goes through -- there is no "pending approval" or
// similar step, this is a strict linear progression except for the
// terminal succeeded/failed/cancelled states.
type BuildStatus string

const (
	StatusQueued    BuildStatus = "queued"
	StatusBuilding  BuildStatus = "building"
	StatusPushing   BuildStatus = "pushing"
	StatusSucceeded BuildStatus = "succeeded"
	StatusFailed    BuildStatus = "failed"
	StatusCancelled BuildStatus = "cancelled"
)

// Build is one Kaniko image build from a tenant's git repository. TenantID
// is always resolved server-side by kubeopera-api's BuildHandler from the
// caller's JWT (mirroring cicd-gateway's Pipeline.TenantID) -- build-service
// itself never trusts a client-supplied tenant_id.
type Build struct {
	ID             string      `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID       string      `bun:"tenant_id"                                 json:"tenant_id"`
	AppID          string      `bun:"app_id"                                    json:"app_id"`
	CloudSpaceID   string      `bun:"cloud_space_id"                            json:"cloud_space_id"`
	Repository     string      `bun:"repository"                                json:"repository"`
	Branch         string      `bun:"branch"                                    json:"branch"`
	Commit         string      `bun:"commit"                                    json:"commit,omitempty"`
	DockerfilePath string      `bun:"dockerfile_path"                           json:"dockerfile_path"`
	BuildContext   string      `bun:"build_context"                             json:"build_context"`
	Status         BuildStatus `bun:"status"                                    json:"status"`
	ImageRef       string      `bun:"image_ref"                                 json:"image_ref,omitempty"`
	// JobName is the Kaniko Job's own name in the kubeopera-builds
	// namespace -- GetBuild uses it to sync live status from the Job
	// rather than trusting only what's in Postgres (same sync-on-read
	// convention kubeopera-api's AppService.getAppSynced already uses for
	// KubeOperaApp/Deployment status).
	JobName    string     `bun:"job_name"    json:"-"`
	Error      string     `bun:"error"       json:"error,omitempty"`
	CreatedAt  time.Time  `bun:"created_at"  json:"created_at"`
	StartedAt  *time.Time `bun:"started_at"  json:"started_at,omitempty"`
	FinishedAt *time.Time `bun:"finished_at" json:"finished_at,omitempty"`
	// PipelineID, when set, is the cicd-gateway Pipeline this build reports
	// its progress into -- populated once at creation from the wizard's
	// auto-created (or already-existing) Pipeline for this app's repo.
	// Empty means "don't report" (e.g. a build predating this feature, or
	// one created directly via the API with no pipeline context) -- the
	// background reporter (see build_service.go) simply never starts for
	// these, matching today's behavior exactly.
	PipelineID string `bun:"pipeline_id" json:"pipeline_id,omitempty"`
	// PipelineRunID is set once the background reporter successfully
	// creates the corresponding PipelineRun -- exposed so the frontend can
	// link directly from a build to its pipeline run.
	PipelineRunID string `bun:"pipeline_run_id" json:"pipeline_run_id,omitempty"`
	// Author/Message are the resolved HEAD commit's author name and
	// summary line (see github.ResolveHeadCommit), used only for
	// reportPipelineProgress's initial CreateRun call -- never persisted
	// (this platform's own git-clone-based build has no separate need for
	// them beyond that one report).
	Author  string `bun:"-" json:"-"`
	Message string `bun:"-" json:"-"`
	// GitSecretName, when set, is the name of a persistent per-config
	// Secret (see BuildConfig.GitSecretName) that StartBuild should mount
	// instead of provisioning a new ephemeral one -- set only when this
	// Build was created via CreateBuildFromConfig for a private-repo
	// config. Never populated for a direct CreateBuild call (that path
	// always uses its own one-off ephemeral secret, if any).
	GitSecretName string `bun:"-" json:"-"`
}

func IsTerminal(s BuildStatus) bool {
	return s == StatusSucceeded || s == StatusFailed || s == StatusCancelled
}

// StageState is one Kaniko-build phase's status/timing, read directly off
// a container's status on the Job's pod (see KanikoRunner.StageTimestamps).
// Status values ("queued"/"running"/"success"/"failed") deliberately match
// cicd-gateway's own domain.RunStatus/StageRun.Status strings verbatim, so
// the background reporter (build_service.go) can pass these straight
// through in a PATCH /runs/{id} body with no translation step.
type StageState struct {
	Status     string
	StartedAt  *time.Time
	FinishedAt *time.Time
	// Commit is what the clone stage actually checked out, read from its
	// termination message -- clone stage only, nil until it succeeds.
	// Not part of Equal.
	Commit *ClonedCommit
}

// ClonedCommit is the commit a build's clone container checked out.
type ClonedCommit struct {
	SHA     string
	Author  string
	Message string
}

// Equal compares by value, not pointer identity -- StartedAt/FinishedAt
// are freshly-allocated *time.Time on every poll even when the underlying
// moment hasn't changed, so a plain "!=" on two StageStates would always
// report a change. Used by the background pipeline reporter to decide
// whether a stage's state actually moved since the last poll.
func (s StageState) Equal(o StageState) bool {
	if s.Status != o.Status {
		return false
	}
	return timeEqual(s.StartedAt, o.StartedAt) && timeEqual(s.FinishedAt, o.FinishedAt)
}

func timeEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// BuildConfig registers a repository+branch for webhook-triggered
// auto-rebuild -- created once via the tenant-facing API, then matched
// against incoming push webhooks by (Repository, Branch). Private repos
// are supported via GitSecretName: a persistent per-config Secret
// (distinct from CreateBuild's ephemeral per-build ones, which are
// deleted after each build) that survives across every future webhook
// trigger, since a webhook has no live request to source a fresh
// credential from the way CreateBuild's direct API call does.
type BuildConfig struct {
	ID             string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID       string    `bun:"tenant_id"                                 json:"tenant_id"`
	AppID          string    `bun:"app_id"                                    json:"app_id"`
	CloudSpaceID   string    `bun:"cloud_space_id"                            json:"cloud_space_id"`
	Repository     string    `bun:"repository"                                json:"repository"`
	Branch         string    `bun:"branch"                                    json:"branch"`
	DockerfilePath string    `bun:"dockerfile_path"                           json:"dockerfile_path"`
	BuildContext   string    `bun:"build_context"                             json:"build_context"`
	// GitSecretName is a Secret *name* only (kubeopera-builds namespace) --
	// safe to persist and return to the client, unlike a credential. Empty
	// means public repo, no credential configured.
	GitSecretName string    `bun:"git_secret_name" json:"-"`
	// PipelineID, when set, is carried onto every future build created from
	// this config (e.g. a webhook-triggered rebuild via
	// CreateBuildFromConfig) so it keeps reporting into the same Pipeline
	// the wizard auto-created on the app's first deploy.
	PipelineID string    `bun:"pipeline_id" json:"pipeline_id,omitempty"`
	CreatedAt  time.Time `bun:"created_at"      json:"created_at"`
}

// HasGitCredentials is a client-facing derived flag -- lets the dashboard
// show "private repo, credentials configured" without exposing the
// secret name itself.
func (c *BuildConfig) HasGitCredentials() bool {
	return c.GitSecretName != ""
}
