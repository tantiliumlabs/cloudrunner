package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// WorkflowSubmission is everything needed to start one pipeline run from
// the kubeopera-ci-pipeline WorkflowTemplate.
type WorkflowSubmission struct {
	RunID      string
	PipelineID string
	TenantID   string
	// Parameters are the WorkflowTemplate's arguments, by name.
	Parameters map[string]string
}

// WorkflowSnapshot is the subset of an Argo Workflow's state the run
// mirror needs.
type WorkflowSnapshot struct {
	Name       string
	RunID      string
	Phase      string // "", Pending, Running, Succeeded, Failed, Error
	Message    string
	Shutdown   string // spec.shutdown: "", Stop, Terminate
	StartedAt  *time.Time
	FinishedAt *time.Time
	Nodes      []WorkflowNode
}

// WorkflowNode is one node of a Workflow's status.nodes.
type WorkflowNode struct {
	ID           string
	Name         string
	DisplayName  string
	TemplateName string
	Type         string // Pod, Steps, StepGroup, DAG, Retry, Suspend, Skipped, ...
	Phase        string // Pending, Running, Succeeded, Failed, Error, Skipped, Omitted
	Message      string
	StartedAt    *time.Time
	FinishedAt   *time.Time
	Inputs       map[string]string
	Outputs      map[string]string
	ExitCode     *int
}

// WorkflowEngine runs pipeline runs on Argo Workflows.
type WorkflowEngine interface {
	Submit(ctx context.Context, s WorkflowSubmission) (workflowName string, err error)
	// Resume releases the approval gate in front of environment env.
	Resume(ctx context.Context, workflowName, env string) error
	// Stop ends the run at its current gate/step without running exit
	// handlers' remaining work; the Workflow finishes Failed.
	Stop(ctx context.Context, workflowName string) error
	// Terminate kills the run immediately.
	Terminate(ctx context.Context, workflowName string) error
	Get(ctx context.Context, workflowName string) (*WorkflowSnapshot, error)
	// Watch calls handle for every pipeline Workflow as it changes
	// (including all existing ones at start) until ctx is done.
	Watch(ctx context.Context, handle func(*WorkflowSnapshot)) error
	// NodeLogs returns a node's pod logs (all its containers, in order);
	// tail > 0 limits to the last tail lines.
	NodeLogs(ctx context.Context, workflowName string, node WorkflowNode, tail int) (string, error)
}

// CISecrets manages the Kubernetes Secrets pipeline pods mount.
type CISecrets interface {
	// EnsurePipelineGitSecret stores a pipeline's repository token as
	// git-creds-pipeline-<id> (create or rotate).
	EnsurePipelineGitSecret(ctx context.Context, tenantID, pipelineID, gitToken string) error
	// PipelineGitSecret returns the pipeline's git secret name and token,
	// or ("", "", nil) when the pipeline has none (public repository).
	// A secret labeled for a different tenant is treated as absent.
	PipelineGitSecret(ctx context.Context, tenantID, pipelineID string) (name, token string, err error)
	DeletePipelineGitSecret(ctx context.Context, pipelineID string) error
	// CreateRunTokenSecret stores a run's callback token as ci-run-<runID>.
	CreateRunTokenSecret(ctx context.Context, runID, token string) (name string, err error)
	DeleteRunTokenSecret(ctx context.Context, runID string) error
}

// Errors returned by AppDeployer.
var (
	ErrAppNotReady = errors.New("app is not ready to accept an image change yet")
	ErrAppNotFound = errors.New("app not found")
)

// AppRollout is how far one image has rolled out for an app (kubeopera-
// api's ImageRollout).
type AppRollout struct {
	Phase   string `json:"phase"` // syncing | progressing | ready | failed | superseded | absent (DeploymentReader only)
	Message string `json:"message"`
}

// AppDeployer changes an app's image through KubeOpera's own GitOps deploy
// path and reports its rollout -- implemented by kubeopera-api's internal
// API.
type AppDeployer interface {
	SetAppImage(ctx context.Context, tenantID, appID, image, runID string) (generation int64, err error)
	Rollout(ctx context.Context, tenantID, appID, image string, generation int64) (*AppRollout, error)
}

// ExecutionRepository persists PipelineExecutions.
type ExecutionRepository interface {
	CreateExecution(ctx context.Context, e *domain.PipelineExecution) error
	GetExecution(ctx context.Context, runID string) (*domain.PipelineExecution, error)
	UpdateExecution(ctx context.Context, e *domain.PipelineExecution) error
	// ListActiveExecutions returns a tenant's executions that are queued
	// or running.
	ListActiveExecutions(ctx context.Context, tenantID string) ([]*domain.PipelineExecution, error)
}

// ErrGitConflict: the file changed since it was read (retry from a fresh read).
var ErrGitConflict = errors.New("git file changed concurrently")

// PlatformGit is the platform GitHub App: tokens to clone platform
// repositories, and file reads/commits on the gitops repository.
// Repository is "owner/name".
type PlatformGit interface {
	InstallationToken(ctx context.Context, repository string) (string, error)
	GetFile(ctx context.Context, repository, path, branch string) (content, blobSHA string, err error)
	// PutFile commits content; blobSHA is the version read (ErrGitConflict
	// if it is no longer current).
	PutFile(ctx context.Context, repository, path, branch, content, blobSHA, message string) (commitSHA string, err error)
}

// DeploymentReader reports how far a platform Deployment has rolled out
// the image imageName pinned to pin.
type DeploymentReader interface {
	DeploymentRollout(ctx context.Context, namespace, name, imageName string, pin domain.ImagePin) (*AppRollout, error)
}
