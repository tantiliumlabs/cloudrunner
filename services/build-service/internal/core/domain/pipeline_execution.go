package domain

import (
	"strings"
	"time"
)

// Execution statuses of an engine=argo pipeline run (mirrors cicd-gateway's
// run statuses).
const (
	RunQueued           = "queued"
	RunRunning          = "running"
	RunAwaitingApproval = "awaiting_approval"
	RunSuccess          = "success"
	RunFailed           = "failed"
	RunCancelled        = "cancelled"
	RunSkipped          = "skipped"
)

// IsRunTerminal reports whether an execution status is final.
func IsRunTerminal(status string) bool {
	return status == RunSuccess || status == RunFailed || status == RunCancelled
}

// PipelineExecution is this service's record of one engine=argo pipeline
// run it executes on Argo Workflows. Table pipeline_executions (bun's
// default pluralized name, like Build -> builds).
type PipelineExecution struct {
	RunID             string        `bun:"run_id,pk"`
	PipelineID        string        `bun:"pipeline_id"`
	TenantID          string        `bun:"tenant_id"`
	WorkflowName      string        `bun:"workflow_name"`
	ImageRepo         string        `bun:"image_repo"`
	ImageTag          string        `bun:"image_tag"`
	ImageDigest       string        `bun:"image_digest"`
	Spec              RunSpec       `bun:"spec,type:jsonb"`
	RunTokenHash      string        `bun:"run_token_hash"`
	DeployGenerations map[int]int64 `bun:"deploy_generations,type:jsonb"`
	// GitopsDeploys records each gitops environment's pin change, for
	// verifying the rollout and reverting it.
	GitopsDeploys map[int]GitopsDeploy `bun:"gitops_deploys,type:jsonb"`
	Status        string               `bun:"status"`
	CreatedAt     time.Time            `bun:"created_at"`
	FinishedAt    *time.Time           `bun:"finished_at"`
}

// ImageRef is the tag reference this run pushes.
func (e *PipelineExecution) ImageRef() string {
	return e.ImageRepo + ":" + e.ImageTag
}

// DeployImage is the reference deployed to every environment: pinned to
// the scanned digest once known, so every environment runs exactly the
// bytes that passed the scan, whatever happens to the tag later.
func (e *PipelineExecution) DeployImage() string {
	if e.ImageDigest != "" {
		return e.ImageRef() + "@" + e.ImageDigest
	}
	return e.ImageRef()
}

// PlatformTenantID owns the pipelines that build the platform's own
// services (same reserved ID as cicd-gateway's).
const PlatformTenantID = "platform"

// GitopsDeploy is one gitops environment's pin change by a run.
type GitopsDeploy struct {
	Previous ImagePin `json:"previous"`
	Deployed ImagePin `json:"deployed"`
	Commit   string   `json:"commit"`
	Reverted bool     `json:"reverted"`
	// Absent: the Deployment didn't exist when the pin was committed (the
	// app is switched off in this environment), so there is no rollout to
	// verify.
	Absent bool `json:"absent,omitempty"`
}

// RunSpec is a run's frozen definition, as cicd-gateway sent it at start.
type RunSpec struct {
	Commit   string           `json:"commit"`
	Branch   string           `json:"branch"`
	Pipeline PipelineSnapshot `json:"pipeline"`
	// ChecksOnly: a pull request run (test, build, scan; no environments).
	ChecksOnly bool `json:"checks_only,omitempty"`
}

// PipelineSnapshot is the pipeline definition a run executes.
type PipelineSnapshot struct {
	ID                string            `json:"id"`
	TenantID          string            `json:"tenant_id"`
	Name              string            `json:"name"`
	Repository        string            `json:"repository"`
	Provider          string            `json:"provider"`
	DockerfilePath    string            `json:"dockerfile_path"`
	BuildContext      string            `json:"build_context"`
	TestImage         string            `json:"test_image"`
	TestCommand       string            `json:"test_command"`
	ScanSeverity      string            `json:"scan_severity"`
	ScanIgnoreUnfixed bool              `json:"scan_ignore_unfixed"`
	SignImage         bool              `json:"sign_image"`
	Environments      []EnvironmentSpec `json:"environments"`
	// ImageRepo is set for platform pipelines only: the image's own
	// repository (e.g. ghcr.io/example/auth-service).
	ImageRepo string `json:"image_repo,omitempty"`
	// BuildArgs (Docker build arguments, never secrets) and TagSuffix
	// (image tag "<commit>-<suffix>"): platform pipelines only.
	BuildArgs map[string]string `json:"build_args,omitempty"`
	TagSuffix string            `json:"tag_suffix,omitempty"`
}

// IsPlatform reports whether this pipeline builds the platform itself.
func (p *PipelineSnapshot) IsPlatform() bool { return p.TenantID == PlatformTenantID }

// Environment targets.
const (
	TargetApp    = "app"    // a tenant app, through kubeopera-api (default)
	TargetGitops = "gitops" // a platform service: pin in a gitops overlay
)

// GitopsTarget is where a platform environment's image is pinned and the
// Deployment that runs it.
type GitopsTarget struct {
	Repository string `json:"repository"` // owner/name
	Branch     string `json:"branch"`     // default main
	Path       string `json:"path"`       // kustomization.yaml with the images: pin
	ImageName  string `json:"image_name"` // images[].name to set
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
}

// EnvironmentSpec is one promotion target: an app in a tenant vCluster.
type EnvironmentSpec struct {
	Position         int    `json:"position"`
	Name             string `json:"name"`
	CloudSpaceID     string `json:"cloud_space_id"`
	TenantCRName     string `json:"tenant_cr_name"`
	AppID            string `json:"app_id"`
	AppName          string `json:"app_name"`
	RequiresApproval bool   `json:"requires_approval"`
	// Target is TargetApp (or empty) or TargetGitops (platform only).
	Target string        `json:"target,omitempty"`
	Gitops *GitopsTarget `json:"gitops,omitempty"`
}

// IsGitops reports whether the environment deploys by gitops pin.
func (e *EnvironmentSpec) IsGitops() bool { return e.Target == TargetGitops }

// Environment returns the environment at position pos, or nil.
func (s *RunSpec) Environment(pos int) *EnvironmentSpec {
	for i := range s.Pipeline.Environments {
		if s.Pipeline.Environments[i].Position == pos {
			return &s.Pipeline.Environments[i]
		}
	}
	return nil
}

// CloneURL is the HTTPS clone URL of the pipeline's repository.
func (p *PipelineSnapshot) CloneURL() string {
	host := "github.com"
	if p.Provider == "gitlab" {
		host = "gitlab.com"
	}
	return "https://" + host + "/" + strings.TrimSuffix(p.Repository, ".git") + ".git"
}

// GitAuthUser is the username paired with a token for HTTPS clones.
func (p *PipelineSnapshot) GitAuthUser() string {
	if p.Provider == "gitlab" {
		return "oauth2"
	}
	return "x-access-token"
}
