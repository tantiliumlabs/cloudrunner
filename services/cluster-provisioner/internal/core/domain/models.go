// Package domain holds cluster-provisioner's core model: one ProvisionJob
// per Terraform operation host-cluster-controller requests (Phase 15, Tier
// 2). Mirrors build-service's Build/BuildStatus shape deliberately -- the
// same "one Job per operation, poll status/logs via a k8s Job" pattern,
// just driving Terraform instead of Kaniko.
package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type Topology string

const (
	TopologyVanillaKubeadm Topology = "vanilla_kubeadm"
	TopologyEKS            Topology = "eks"
)

type ProvisionStatus string

const (
	StatusQueued    ProvisionStatus = "queued"
	StatusPlanning  ProvisionStatus = "planning"
	StatusApplying  ProvisionStatus = "applying"
	StatusSucceeded ProvisionStatus = "succeeded"
	StatusFailed    ProvisionStatus = "failed"
)

// ProvisionJob is one Terraform apply run against a real cloud account,
// creating (or, later, tearing down) the base infrastructure for a
// HostCluster. HostClusterController creates one of these via StartProvision
// and polls GetStatus until it reaches a terminal state, then reads
// KubeconfigSecretRef to hand off into its own BootstrappingFlux step --
// see host-cluster-controller's Provisioning phase.
type ProvisionJob struct {
	bun.BaseModel `bun:"table:provision_jobs,alias:provision_job"`

	ID        string `bun:"id,pk" json:"id"`
	ClusterID string `bun:"cluster_id,notnull" json:"cluster_id"`

	Topology          Topology `bun:"topology,notnull" json:"topology"`
	Provider          string   `bun:"provider,notnull" json:"provider"`
	Region            string   `bun:"region,notnull" json:"region"`
	NodeCount         int      `bun:"node_count,notnull" json:"node_count"`
	InstanceType      string   `bun:"instance_type,notnull" json:"instance_type"`
	KubernetesVersion string   `bun:"kubernetes_version,notnull" json:"kubernetes_version"`
	// ControlPlaneCount is vanilla_kubeadm-only -- see EnvTemplateData's own
	// doc comment. Defaults to 1 (existing single-control-plane behavior)
	// both here and in RenderTerraformEnvironment, so an old row/request
	// with no value set still renders exactly as it always has.
	ControlPlaneCount int `bun:"control_plane_count,notnull,default:1" json:"control_plane_count"`
	// CredentialID references a row in auth-service's cloud_credentials
	// table -- resolved to real plaintext exactly once, immediately before
	// StartJob, never persisted here.
	CredentialID string `bun:"credential_id,notnull" json:"credential_id"`
	// TerraformEnvironment names the environments/<name> directory in
	// gitops-iac's infrastructure/terraform tree this job applies --
	// generated per-cluster (e.g. "cluster-<clusterID>"), never one of the
	// team's own existing development/staging/production directories.
	TerraformEnvironment string `bun:"terraform_environment,notnull" json:"terraform_environment"`

	Status ProvisionStatus `bun:"status,notnull" json:"status"`
	// Message carries the real Terraform error text on Failed, or a
	// human-readable phase description otherwise -- never a generic
	// placeholder (see Tier 1's ValidatingAccess precedent for why this
	// matters to the caller-facing UX).
	Message string `bun:"message" json:"message,omitempty"`
	// JobName is the batchv1.Job this ProvisionJob's Terraform run executes
	// as, in the kubeopera-provisioning namespace.
	JobName string `bun:"job_name" json:"job_name,omitempty"`
	// KubeconfigSecretName is set once Status=Succeeded -- the name of the
	// Secret (in kubeopera-provisioning) TerraformRunner.Outputs wrote the
	// resulting cluster's kubeconfig into. Never the kubeconfig bytes
	// themselves -- this table only ever stores a pointer to the Secret.
	KubeconfigSecretName string `bun:"kubeconfig_secret_name" json:"kubeconfig_secret_name,omitempty"`

	CreatedAt  time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt  time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	FinishedAt *time.Time `bun:"finished_at" json:"finished_at,omitempty"`
}

// CloudCredentialPayload is the decrypted shape resolved from auth-service's
// cloud_credentials store immediately before starting a Terraform Job --
// mirrors auth-service/internal/application/cloudcredential.Payload
// (kept as a separate type here rather than a shared import, since these
// are two independent Go modules in this monorepo, per this codebase's
// established "canonical source + no real cross-module import" convention).
type CloudCredentialPayload struct {
	AccessKeyID     string
	SecretAccessKey string
	RoleARN         string
	ExternalID      string
}
