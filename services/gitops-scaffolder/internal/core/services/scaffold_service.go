// Package services implements gitops-scaffolder's orchestration: create a
// ScaffoldJob row, start the generate-gitops-env Job, let callers poll
// status/logs. Mirrors cluster-provisioner's ProvisionService shape
// deliberately -- the same "one Job per long-running operation" pattern.
package services

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/ports"
)

type ScaffoldService struct {
	repo   ports.ScaffoldJobRepository
	runner ports.ScaffoldRunner
}

func NewScaffoldService(repo ports.ScaffoldJobRepository, runner ports.ScaffoldRunner) *ScaffoldService {
	return &ScaffoldService{repo: repo, runner: runner}
}

// StartInput is what host-cluster-controller supplies (via its own
// internal/scaffolder/client.go) to begin generating a HostCluster's tree.
type StartInput struct {
	ClusterID                 string
	Slug                      string
	Domain                    string
	Region                    string
	TargetKubeconfigSecretRef string
	GitRepoURL                string
	GitCredentialSecretRef    string
	GitBranch                 string
	RegistryPullSecretRef     string
}

// Start persists the ScaffoldJob row then starts the Job. Returns the
// created job even if StartJob itself fails -- the row's Status/Message
// records that failure rather than losing the attempt, matching
// cluster-provisioner's ProvisionService.Start convention exactly.
func (s *ScaffoldService) Start(ctx context.Context, input StartInput) (*domain.ScaffoldJob, error) {
	branch := input.GitBranch
	if branch == "" {
		branch = "main"
	}

	job := &domain.ScaffoldJob{
		ID:                        uuid.NewString(),
		ClusterID:                 input.ClusterID,
		Slug:                      input.Slug,
		Domain:                    input.Domain,
		Region:                    input.Region,
		TargetKubeconfigSecretRef: input.TargetKubeconfigSecretRef,
		GitRepoURL:                input.GitRepoURL,
		GitCredentialSecretRef:    input.GitCredentialSecretRef,
		GitBranch:                 branch,
		RegistryPullSecretRef:     input.RegistryPullSecretRef,
		GitOpsPath:                "fluxcd/clusters/" + input.Slug,
		Status:                    domain.StatusQueued,
	}
	if err := s.repo.Create(ctx, job); err != nil {
		return nil, fmt.Errorf("persist scaffold job: %w", err)
	}

	jobName, err := s.runner.StartJob(ctx, job)
	if err != nil {
		job.Status = domain.StatusFailed
		job.Message = fmt.Sprintf("failed to start scaffold job: %v", err)
		now := time.Now().UTC()
		job.FinishedAt = &now
		_ = s.repo.Update(ctx, job)
		return job, nil
	}

	job.JobName = jobName
	job.Status = domain.StatusRunning
	if err := s.repo.Update(ctx, job); err != nil {
		return nil, fmt.Errorf("persist started scaffold job: %w", err)
	}
	return job, nil
}

// GetStatus is sync-on-read, matching ProvisionService.GetStatus and
// kubeopera-api's own getAppSynced convention: every call reconciles the
// stored row against the Job's live k8s state before returning it.
func (s *ScaffoldService) GetStatus(ctx context.Context, id string) (*domain.ScaffoldJob, error) {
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

func (s *ScaffoldService) GetLogs(ctx context.Context, id string) (string, error) {
	job, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return "", err
	}
	if job.JobName == "" {
		return "", nil
	}
	return s.runner.Logs(ctx, job.JobName)
}

func isTerminal(status domain.ScaffoldStatus) bool {
	return status == domain.StatusSucceeded || status == domain.StatusFailed
}
