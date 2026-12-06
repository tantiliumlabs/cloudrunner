// Package domain holds gitops-scaffolder's core model: one ScaffoldJob per
// "generate this HostCluster's GitOps tree" request from host-cluster-
// controller's GeneratingGitOpsTree phase (Phase 17, Stage 4). Mirrors
// cluster-provisioner's ProvisionJob shape deliberately -- the same "one Job
// per long-running operation, poll status via a k8s Job" pattern, just
// driving tools/generate-gitops-env instead of Terraform.
package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type ScaffoldStatus string

const (
	StatusQueued    ScaffoldStatus = "queued"
	StatusRunning   ScaffoldStatus = "running"
	StatusSucceeded ScaffoldStatus = "succeeded"
	StatusFailed    ScaffoldStatus = "failed"
)

// ScaffoldJob is one generate-gitops-env run against a real target cluster
// and a real target git repository, producing (and pushing) a complete,
// customer-specific Flux tree. HostClusterController creates one of these
// via Start and polls GetStatus until it reaches a terminal state, then
// falls through into its own InstallingKubeOpera phase, which points Flux
// at the tree this job just pushed.
type ScaffoldJob struct {
	bun.BaseModel `bun:"table:scaffold_jobs,alias:scaffold_job"`

	ID        string `bun:"id,pk" json:"id"`
	ClusterID string `bun:"cluster_id,notnull" json:"cluster_id"`
	Slug      string `bun:"slug,notnull" json:"slug"`
	Domain    string `bun:"domain,notnull" json:"domain"`
	Region    string `bun:"region" json:"region,omitempty"`

	// TargetKubeconfigSecretRef names the Secret (in kubeopera-system, on
	// THIS host -- gitops-scaffolder's own cluster, not the target) holding
	// the target HostCluster's kubeconfig. Copied from
	// host-cluster-controller's own SecretClient.StoreKubeconfig output --
	// see Tier 1/2's identical convention. Needed to poll the target's
	// sealed-secrets Deployment and fetch its cert (see Stage 2c).
	TargetKubeconfigSecretRef string `bun:"target_kubeconfig_secret_ref,notnull" json:"target_kubeconfig_secret_ref"`

	// GitRepoURL/GitCredentialSecretRef: empty GitRepoURL means "use the
	// platform's own default gitops-iac repo + credentials" (matching
	// kubeopera-api's existing default-repo convention); both set means a
	// genuinely self-hosting customer's own repo -- both paths confirmed
	// in scope for this pass (Phase 17 Stage 4 decision).
	GitRepoURL             string `bun:"git_repo_url" json:"git_repo_url,omitempty"`
	GitCredentialSecretRef string `bun:"git_credential_secret_ref" json:"git_credential_secret_ref,omitempty"`
	GitBranch              string `bun:"git_branch,notnull,default:'main'" json:"git_branch"`

	// RegistryPullSecretRef, when set, names a Secret (in kubeopera-system,
	// on this host) holding a customer-supplied registry PAT
	// (username/password keys) -- resolved once, used to build the
	// ghcr-pull dockerconfigjson the generated tree seals into every
	// namespace. Empty means fall back to the platform's own default
	// credential (see scaffold_job.go).
	RegistryPullSecretRef string `bun:"registry_pull_secret_ref" json:"registry_pull_secret_ref,omitempty"`

	Status ScaffoldStatus `bun:"status,notnull" json:"status"`
	// Message carries the real underlying error on Failed, or a
	// human-readable phase description otherwise -- same convention as
	// ProvisionJob.Message.
	Message string `bun:"message" json:"message,omitempty"`
	JobName string `bun:"job_name" json:"job_name,omitempty"`
	// GitOpsPath is the resulting tree's own path inside GitRepoURL, once
	// known (computed deterministically from Slug, but recorded here so a
	// caller need not re-derive it) -- "fluxcd/clusters/<slug>".
	GitOpsPath string `bun:"gitops_path" json:"gitops_path,omitempty"`

	CreatedAt  time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt  time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	FinishedAt *time.Time `bun:"finished_at" json:"finished_at,omitempty"`
}
