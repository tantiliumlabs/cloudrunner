// Package services implements cluster-provisioner's orchestration: create a
// ProvisionJob row, resolve its cloud credential exactly once, start the
// Terraform Job, and let callers poll status/logs/outputs. Mirrors
// build-service's BuildService shape (StartBuild -> poll GetBuild/GetLogs)
// deliberately, since it's the same "one Job per long-running operation"
// architecture applied to Terraform instead of Kaniko.
package services

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/ports"
)

type ProvisionService struct {
	repo       ports.ProvisionJobRepository
	runner     ports.TerraformRunner
	credential ports.CloudCredentialResolver
}

func NewProvisionService(repo ports.ProvisionJobRepository, runner ports.TerraformRunner, credential ports.CloudCredentialResolver) *ProvisionService {
	return &ProvisionService{repo: repo, runner: runner, credential: credential}
}

// StartInput is what a caller (kubeopera-api, on host-cluster-controller's
// behalf -- see Tier 2.3) supplies to begin provisioning.
type StartInput struct {
	ClusterID            string
	Topology             domain.Topology
	Provider             string
	Region               string
	NodeCount            int
	InstanceType         string
	KubernetesVersion    string
	CredentialID         string
	TerraformEnvironment string
	// ControlPlaneCount is vanilla_kubeadm-only -- see
	// RenderTerraformEnvironment's own doc comment. 0 defaults to 1.
	ControlPlaneCount int
}

// Start resolves the credential immediately (fail fast on a bad/missing
// credential reference before ever creating a Job), persists the
// ProvisionJob row, then starts the Terraform Job. Returns the created
// job even if StartJob itself fails -- the row's Status/Message records
// that failure rather than losing the attempt entirely, matching this
// codebase's "record the failed attempt, don't just error out" convention
// (e.g. HostCluster's own ValidatingAccess phase).
func (s *ProvisionService) Start(ctx context.Context, input StartInput) (*domain.ProvisionJob, error) {
	cred, err := s.credential.Resolve(ctx, input.CredentialID)
	if err != nil {
		return nil, fmt.Errorf("resolve cloud credential: %w", err)
	}

	job := &domain.ProvisionJob{
		ID:                   uuid.NewString(),
		ClusterID:            input.ClusterID,
		Topology:             input.Topology,
		Provider:             input.Provider,
		Region:               input.Region,
		NodeCount:            input.NodeCount,
		InstanceType:         input.InstanceType,
		KubernetesVersion:    input.KubernetesVersion,
		CredentialID:         input.CredentialID,
		TerraformEnvironment: input.TerraformEnvironment,
		ControlPlaneCount:    input.ControlPlaneCount,
		Status:               domain.StatusQueued,
	}
	if err := s.repo.Create(ctx, job); err != nil {
		return nil, fmt.Errorf("persist provision job: %w", err)
	}

	jobName, err := s.runner.StartJob(ctx, job, cred)
	if err != nil {
		job.Status = domain.StatusFailed
		job.Message = fmt.Sprintf("failed to start terraform job: %v", err)
		now := time.Now().UTC()
		job.FinishedAt = &now
		_ = s.repo.Update(ctx, job)
		return job, nil
	}

	job.JobName = jobName
	job.Status = domain.StatusPlanning
	if err := s.repo.Update(ctx, job); err != nil {
		return nil, fmt.Errorf("persist started provision job: %w", err)
	}
	return job, nil
}

// GetStatus is sync-on-read (matches kubeopera-api's own getAppSynced
// convention, rather than a new background poller): every GetStatus call
// reconciles the stored row against the Job's live k8s state, persisting
// any change, before returning it.
func (s *ProvisionService) GetStatus(ctx context.Context, id string) (*domain.ProvisionJob, error) {
	job, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if job.JobName == "" || isTerminal(job.Status) {
		return job, nil
	}

	status, message, err := s.runner.JobStatus(ctx, job.JobName)
	if err != nil {
		return job, nil // best-effort -- return the last-known row rather than failing the read
	}

	changed := status != job.Status || message != job.Message
	job.Status = status
	job.Message = message

	// KubeconfigSecretName only ever records the (deterministic, already
	// computable) name of the outputs Secret -- never its content. The
	// actual kubeconfig text is fetched fresh, on demand, only by
	// GetKubeconfig below (called once by host-cluster-controller right
	// when it needs to copy it into its own Secret) -- it is deliberately
	// never persisted to Postgres via this sync-on-read path.
	if status == domain.StatusSucceeded && job.KubeconfigSecretName == "" {
		if _, ok, outErr := s.runner.Outputs(ctx, job.JobName); outErr == nil && ok {
			job.KubeconfigSecretName = ports.OutputsSecretName(job.ID)
			changed = true
		}
	}
	if isTerminal(status) && job.FinishedAt == nil {
		now := time.Now().UTC()
		job.FinishedAt = &now
		changed = true
		_ = s.runner.Cleanup(ctx, job.JobName)
	}

	if changed {
		_ = s.repo.Update(ctx, job)
	}
	return job, nil
}

func (s *ProvisionService) GetLogs(ctx context.Context, id string) (string, error) {
	job, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return "", err
	}
	if job.JobName == "" {
		return "", nil
	}
	return s.runner.Logs(ctx, job.JobName)
}

// GetKubeconfig fetches the real kubeconfig content fresh from the job's
// outputs Secret, on demand -- called once by host-cluster-controller right
// when it needs to copy the result into its own kubeconfig Secret (see
// pkg/clusterprovisioner's client). Deliberately never cached in Postgres
// (see GetStatus's own comment on KubeconfigSecretName) -- every call re-
// reads the Secret directly.
func (s *ProvisionService) GetKubeconfig(ctx context.Context, id string) (string, error) {
	job, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return "", err
	}
	if job.Status != domain.StatusSucceeded || job.JobName == "" {
		return "", fmt.Errorf("provision job %s has not succeeded yet (status=%s)", id, job.Status)
	}
	kubeconfig, ok, err := s.runner.Outputs(ctx, job.JobName)
	if err != nil {
		return "", fmt.Errorf("read outputs: %w", err)
	}
	if !ok {
		return "", fmt.Errorf("provision job %s succeeded but has no outputs yet", id)
	}
	return kubeconfig, nil
}

func isTerminal(status domain.ProvisionStatus) bool {
	return status == domain.StatusSucceeded || status == domain.StatusFailed
}
