package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
)

// ProvisionJobRepository persists ProvisionJob rows -- one per Terraform
// operation host-cluster-controller has requested.
type ProvisionJobRepository interface {
	Create(ctx context.Context, job *domain.ProvisionJob) error
	GetByID(ctx context.Context, id string) (*domain.ProvisionJob, error)
	Update(ctx context.Context, job *domain.ProvisionJob) error
}

// TerraformRunner drives one Terraform apply per ProvisionJob as a
// dedicated batchv1.Job, mirroring build-service's KanikoRunner shape
// (StartBuild/JobStatus/Logs) with one addition -- Outputs, since a
// successful apply's whole purpose is producing a usable kubeconfig for
// host-cluster-controller to hand off into its own BootstrappingFlux step.
type TerraformRunner interface {
	// StartJob creates the Job and returns its name. credential is resolved
	// once by the caller (via CloudCredentialResolver) and passed through
	// here as a short-lived Secret mounted into the Job -- never persisted
	// by cluster-provisioner itself.
	StartJob(ctx context.Context, job *domain.ProvisionJob, credential domain.CloudCredentialPayload) (jobName string, err error)
	JobStatus(ctx context.Context, jobName string) (status domain.ProvisionStatus, message string, err error)
	// Logs is a plain synchronous full-text fetch, not a stream -- matches
	// build-service's own real mechanism; callers poll this on an interval
	// for "live" behavior rather than a new SSE/streaming transport.
	Logs(ctx context.Context, jobName string) (string, error)
	// Outputs reads the Job's own output Secret (written by the
	// terraform-runner container via its in-cluster ServiceAccount once
	// apply succeeds) and returns the kubeconfig it holds. ok=false, no
	// error, if the Job hasn't reached that point yet.
	Outputs(ctx context.Context, jobName string) (kubeconfig string, ok bool, err error)
	// Cleanup removes the Job's short-lived credential Secret -- called
	// once the job reaches a terminal state, mirroring
	// KanikoRunner.CleanupBuild's ephemeral-Secret lifecycle.
	Cleanup(ctx context.Context, jobName string) error
}

// CloudCredentialResolver resolves a cloud_credentials row (by ID, from
// auth-service) to its decrypted plaintext -- called exactly once,
// immediately before StartJob, and never cached or persisted.
type CloudCredentialResolver interface {
	Resolve(ctx context.Context, credentialID string) (domain.CloudCredentialPayload, error)
}

// OutputsSecretName is the deterministic name of the k8s Secret a
// ProvisionJob's outputs (currently just "kubeconfig") land in, in
// kubeopera-provisioning -- a single source of truth shared by the
// TerraformJobRunner adapter (which creates/reads it) and the services
// layer (which only ever needs the name, never the content, for its own
// sync-on-read status persistence -- see ProvisionService.GetStatus).
func OutputsSecretName(jobID string) string {
	return "provision-" + jobID + "-outputs"
}
