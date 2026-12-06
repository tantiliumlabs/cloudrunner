// Package ports holds the interfaces the core services depend on. Manifests
// cross this boundary as plain map[string]interface{} (the JSON shape of a
// Kubernetes object), so the core never imports client-go.
package ports

import (
	"context"
	"io"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// ---- persistence ------------------------------------------------------------

type RunRepository interface {
	// UpsertRun writes the row keyed on (cluster, namespace, name) and
	// NOTIFYs workflow_runs in the same transaction. rec.ID/UpdatedAt are
	// filled from the stored row.
	UpsertRun(ctx context.Context, rec *domain.WorkflowRecord) error
	MarkRunDeleted(ctx context.Context, clusterID, namespace, name, uid string, at time.Time) error
	// GetRun returns (nil, nil) when there is no such row.
	GetRun(ctx context.Context, clusterID, namespace, name string) (*domain.WorkflowRecord, error)
	ListRuns(ctx context.Context, scope domain.Scope, f domain.RunFilter) ([]domain.WorkflowRecord, int, error)
	Summary(ctx context.Context, scope domain.Scope, f domain.RunFilter) (domain.RunSummary, error)
	PruneRuns(ctx context.Context, finishedBefore time.Time) (int, error)
}

type ClusterStore interface {
	UpsertCluster(ctx context.Context, c *domain.WorkflowCluster) error
	ListClusters(ctx context.Context) ([]domain.WorkflowCluster, error)
	DeleteClustersExcept(ctx context.Context, keep []string) error
	// RenameCluster moves every record of cluster `from` to `to` -- used
	// when the host gets registered and its provisional id is replaced.
	RenameCluster(ctx context.Context, from, to string) error
}

type ActionRepository interface {
	CreateAction(ctx context.Context, a *domain.WorkflowAction) error
	ListActions(ctx context.Context, clusterID, namespace, name string, limit int) ([]domain.WorkflowAction, error)
}

type GrantRepository interface {
	ListGrants(ctx context.Context, tenantID string) ([]domain.AccessGrant, error)
	CreateGrant(ctx context.Context, g *domain.AccessGrant) error
	DeleteGrant(ctx context.Context, id string) error
}

type PipelineRepository interface {
	CreatePipeline(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error
	// UpdatePipeline saves p and, when v is non-nil, inserts it as a new
	// version -- atomically.
	UpdatePipeline(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error
	// GetPipeline returns (nil, nil) when there is no such pipeline for
	// tenantID ("" = any tenant, admin reads only).
	GetPipeline(ctx context.Context, tenantID, id string) (*domain.DataPipeline, error)
	FindPipelineByName(ctx context.Context, tenantID, name string) (*domain.DataPipeline, error)
	ListPipelines(ctx context.Context, tenantID string) ([]domain.DataPipeline, error)
	DeletePipeline(ctx context.Context, tenantID, id string) error
	ListVersions(ctx context.Context, pipelineID string) ([]domain.DataPipelineVersion, error)
	GetVersion(ctx context.Context, pipelineID string, version int) (*domain.DataPipelineVersion, error)
	// ListGitPipelines returns every Git-sourced pipeline, all tenants.
	ListGitPipelines(ctx context.Context) ([]domain.DataPipeline, error)
	SetGitStatus(ctx context.Context, id string, status *domain.GitSyncStatus) error
}

// NotificationRepository makes each (run, channel) notification happen once.
type NotificationRepository interface {
	// ClaimNotification records the attempt; false when it was already
	// claimed (by this or an earlier process).
	ClaimNotification(ctx context.Context, runUID, channel string) (bool, error)
	FinishNotification(ctx context.Context, runUID, channel, result, detail string) error
}

// MLRepository is the model registry and the ML stage controller's state.
type MLRepository interface {
	// RegisterVersion creates the model on first use (by tenant + name),
	// then allocates the next version for v -- atomically, and only once
	// per run: when v.RunUID already registered a version of this model,
	// that version is returned (v filled from it) and created is false.
	// uriFor gives the new version's storage URI from its number.
	RegisterVersion(ctx context.Context, m *domain.MLModel, v *domain.MLModelVersion, uriFor func(version int) string) (created bool, err error)
	// GetModel / FindModel return (nil, nil) when absent; tenantID ""
	// matches any tenant (admin reads, internal use).
	GetModel(ctx context.Context, tenantID, id string) (*domain.MLModel, error)
	FindModel(ctx context.Context, tenantID, name string) (*domain.MLModel, error)
	ListModels(ctx context.Context, tenantID string) ([]domain.MLModel, error)
	SetProductionVersion(ctx context.Context, modelID string, version *int) error
	GetModelVersion(ctx context.Context, modelID string, version int) (*domain.MLModelVersion, error)
	ListModelVersions(ctx context.Context, modelID string) ([]domain.MLModelVersion, error)
	UpdateModelVersion(ctx context.Context, v *domain.MLModelVersion) error

	GetDeployment(ctx context.Context, modelID, env string) (*domain.MLDeployment, error)
	ListDeployments(ctx context.Context, modelID string) ([]domain.MLDeployment, error)
	SaveDeployment(ctx context.Context, d *domain.MLDeployment) error
	// DeploymentByHost finds the deployment serving a public hostname.
	DeploymentByHost(ctx context.Context, host string) (*domain.MLDeployment, error)

	GetStageAction(ctx context.Context, runUID, stage string) (*domain.MLStageAction, error)
	SaveStageAction(ctx context.Context, a *domain.MLStageAction) error
	// ListStageActions lists one stage's actions in one state (e.g.
	// approvals still waiting), newest first.
	ListStageActions(ctx context.Context, stage, result string) ([]domain.MLStageAction, error)
}

type NamespaceRepository interface {
	GetTenantNamespace(ctx context.Context, tenantID string) (*domain.TenantDataNamespace, error)
	UpsertTenantNamespace(ctx context.Context, n *domain.TenantDataNamespace) error
}

type SecretRepository interface {
	ListSecrets(ctx context.Context, tenantID string) ([]domain.DataSecret, error)
	UpsertSecret(ctx context.Context, s *domain.DataSecret) error
	DeleteSecret(ctx context.Context, tenantID, name string) error
}

// ---- clusters ----------------------------------------------------------------

// ClusterSource lists KubeOpera's registered clusters.
type ClusterSource interface {
	ListClusters(ctx context.Context) ([]domain.RegisteredCluster, error)
}

// ClusterInfo is the cluster tag every normalized record carries.
type ClusterInfo struct {
	ID       string
	Name     string
	Provider string
	Region   string
	IsHost   bool
}

// WatchHandler receives normalized Workflows from one cluster.
type WatchHandler struct {
	Upsert func(rec *domain.WorkflowRecord)
	Delete func(namespace, name, uid string)
}

// ArgoCluster is one watched cluster's Argo surface.
type ArgoCluster interface {
	Info() ClusterInfo
	Discover(ctx context.Context) (domain.ArgoDiscovery, error)
	// Watch blocks until ctx is done or the watch fails.
	Watch(ctx context.Context, h WatchHandler) error
	Shutdown(ctx context.Context, namespace, name, strategy string) error
	// Retry retries a finished Workflow in place through argo-server.
	// ErrUnavailable means argo-server can't be reached on this cluster.
	Retry(ctx context.Context, namespace, name string) error
	// Resubmit creates a new Workflow from the live one's spec, or (when it
	// is gone) from templateRef + params. Returns the new name.
	Resubmit(ctx context.Context, namespace, name, templateRef string, params, labels map[string]string) (string, error)
	SubmitFromTemplate(ctx context.Context, namespace, template string, params, labels map[string]string) (string, error)
	// CompleteSuspendedNode finishes a running suspend node (selected by
	// its template name) through argo-server: Succeeded with the given
	// output parameters, or Failed with message.
	CompleteSuspendedNode(ctx context.Context, namespace, workflow, templateName string, succeeded bool, message string, outputs map[string]string) error
	NodeLogs(ctx context.Context, namespace, workflow, nodeID string, tail int) (string, error)
	FollowNodeLogs(ctx context.Context, namespace, workflow, nodeID string, emit func(line string) error) error
}

// ClusterRegistry tracks the clusters to watch, refreshed from ClusterSource.
type ClusterRegistry interface {
	Refresh(ctx context.Context) error
	Get(clusterID string) (ArgoCluster, bool)
	List() []ArgoCluster
	HostID() string
}

// ---- data plane (host cluster) ---------------------------------------------

// NamespaceSpec is everything a tenant data namespace is provisioned with.
type NamespaceSpec struct {
	Name     string
	TenantID string

	QuotaCPU, QuotaMemory, QuotaPods string
	MaxCPU, MaxMemory                string
	DefaultCPU, DefaultMemory        string

	EgressPorts       []int
	EgressExceptCIDRs []string

	ArtifactEndpoint  string
	ArtifactRegion    string
	ArtifactBucket    string
	ArtifactKeyFormat string
	ArtifactInsecure  bool
	ArtifactAccessKey string
	ArtifactSecretKey string

	// ML pipelines. QuotaGPU caps requests.nvidia.com/gpu ("0" when the
	// installation has no GPUs, so none can be requested). MLflow* lets
	// steps reach the shared tracking server; MLflowUser/Password become
	// the namespace's mlflow-creds Secret ("" = tracking off).
	QuotaGPU        string
	MLflowNamespace string
	MLflowPort      int
	MLflowUser      string
	MLflowPassword  string
}

// DataPlane is the host cluster's data-pipeline surface (the
// argo-workflows-data controller's side).
type DataPlane interface {
	EnsureNamespace(ctx context.Context, spec NamespaceSpec) error
	// ReadSecret returns (nil, false, nil) when the Secret doesn't exist.
	ReadSecret(ctx context.Context, namespace, name string) (map[string][]byte, bool, error)
	UpsertSecret(ctx context.Context, namespace, name string, labels map[string]string, data map[string][]byte) error
	DeleteSecret(ctx context.Context, namespace, name string) error

	// Apply creates or replaces a WorkflowTemplate or CronWorkflow.
	Apply(ctx context.Context, obj map[string]interface{}) error
	Delete(ctx context.Context, kind, namespace, name string) error
	// DeleteTemplates removes this pipeline's WorkflowTemplates whose names
	// aren't in keep.
	DeleteTemplates(ctx context.Context, namespace, pipelineID string, keep map[string]bool) error
	SetCronSuspended(ctx context.Context, namespace, name string, suspended bool) error
	// Submit creates a Workflow and returns its generated name.
	Submit(ctx context.Context, obj map[string]interface{}) (string, error)
	// Lint asks argo-server to lint a WorkflowTemplate. ErrNotConfigured
	// when no argo-server is configured (lint is then skipped).
	Lint(ctx context.Context, namespace string, template map[string]interface{}) error
}

// ---- model serving (host cluster) --------------------------------------------

// ServingNamespaceSpec is a tenant's model-serving namespace.
type ServingNamespaceSpec struct {
	Name                            string
	TenantID                        string
	QuotaCPU, QuotaMemory, QuotaGPU string
	// Storage credentials KServe's storage initializer downloads models
	// with (the tenant's own, which can only read its registered models).
	StorageAccessKey, StorageSecretKey, StorageRegion string
	// IngressNamespaces may reach the model servers (Knative's activator
	// and gateway).
	IngressNamespaces []string
}

// Endpoint is a deployment's public, token-protected route: an Ingress on
// Host that forwards to the Knative gateway with UpstreamHost.
type Endpoint struct {
	Namespace    string
	Name         string
	Host         string
	UpstreamHost string
	// Gateway is the Knative gateway Service (namespace/name:port).
	Gateway   string
	TLSSecret string
	AuthURL   string
	Labels    map[string]string
}

// ServingPlane manages KServe InferenceServices and their routes in tenant
// serving namespaces (kubeopera-serve-*; it refuses any other).
type ServingPlane interface {
	EnsureServingNamespace(ctx context.Context, spec ServingNamespaceSpec) error
	// ApplyInferenceService creates or updates (replacing spec) one.
	ApplyInferenceService(ctx context.Context, obj map[string]interface{}) error
	// GetInferenceService returns (nil, nil) when it doesn't exist.
	GetInferenceService(ctx context.Context, namespace, name string) (map[string]interface{}, error)
	// PatchInferenceService applies a JSON merge patch.
	PatchInferenceService(ctx context.Context, namespace, name string, patch map[string]interface{}) error
	DeleteInferenceService(ctx context.Context, namespace, name string) error
	EnsureEndpoint(ctx context.Context, e Endpoint) error
	ReadSecret(ctx context.Context, namespace, name string) (map[string][]byte, bool, error)
	UpsertSecret(ctx context.Context, namespace, name string, labels map[string]string, data map[string][]byte) error
}

// Metrics runs instant PromQL queries.
type Metrics interface {
	// Query returns the first sample's value; ok is false when the result
	// is empty (e.g. no traffic).
	Query(ctx context.Context, promql string) (value float64, ok bool, err error)
}

// ---- integrations ---------------------------------------------------------------

// GitCommit is the newest commit touching a pipeline's definition file.
type GitCommit struct {
	SHA     string
	Message string
}

// GitClient reads pipeline definition files from GitHub / GitLab.
type GitClient interface {
	LatestCommit(ctx context.Context, src domain.GitSource, token string) (GitCommit, error)
	ReadFile(ctx context.Context, src domain.GitSource, token, ref string) ([]byte, error)
}

// Notifier delivers run notifications.
type Notifier interface {
	Slack(ctx context.Context, webhookURL string, msg NotificationMessage) error
	// PagerDuty sends an Events API v2 trigger (resolve=false) or resolve.
	PagerDuty(ctx context.Context, routingKey string, msg NotificationMessage, resolve bool) error
}

// NotificationMessage is what a run notification says.
type NotificationMessage struct {
	Pipeline   string
	TenantID   string
	Run        string
	Phase      string
	FailedStep string
	Reason     string
	Duration   time.Duration
	URL        string
	DedupKey   string
}

// EventsPlane applies a pipeline's Argo Events objects (Secrets copied for
// event sources, EventSource, Sensor, webhook Ingress) in the shared
// events namespace and removes the ones it no longer has.
type EventsPlane interface {
	ApplyEventObjects(ctx context.Context, pipelineID string, objs []map[string]interface{}) error
	DeleteEventObjects(ctx context.Context, pipelineID string) error
	// ReadEventSecret reads a Secret in the events namespace.
	ReadEventSecret(ctx context.Context, name string) (map[string][]byte, bool, error)
}

// Tracking is the shared MLflow server (basic-auth app), driven with its
// admin account.
type Tracking interface {
	// EnsureUser creates the user, or resets its password when it exists.
	EnsureUser(ctx context.Context, username, password string) error
	// EnsureExperiment creates the experiment if needed and gives username
	// MANAGE on it; returns the experiment ID.
	EnsureExperiment(ctx context.Context, name, username string) (string, error)
	ExperimentByName(ctx context.Context, name string) (*TrackingExperiment, error)
	SearchRuns(ctx context.Context, experimentIDs []string, filter string, max int) ([]TrackingRun, error)
	MetricHistory(ctx context.Context, runID, key string) ([]TrackingMetric, error)
	GetRun(ctx context.Context, runID string) (*TrackingRun, error)
}

type TrackingExperiment struct {
	ID   string `json:"experiment_id"`
	Name string `json:"name"`
}

type TrackingRun struct {
	ID           string             `json:"run_id"`
	Name         string             `json:"run_name"`
	ExperimentID string             `json:"experiment_id"`
	Status       string             `json:"status"`
	StartTime    int64              `json:"start_time"`
	EndTime      int64              `json:"end_time,omitempty"`
	Metrics      map[string]float64 `json:"metrics"`
	Params       map[string]string  `json:"params"`
	Tags         map[string]string  `json:"tags"`
}

type TrackingMetric struct {
	Key       string  `json:"key"`
	Value     float64 `json:"value"`
	Step      int64   `json:"step"`
	Timestamp int64   `json:"timestamp"`
}

// ---- artifacts ----------------------------------------------------------------

type ArtifactCredentials struct {
	AccessKey string
	SecretKey string
}

// ArtifactStore is the S3 artifact repository.
type ArtifactStore interface {
	// EnsureTenantCredentials makes sure the tenant has storage credentials
	// confined to prefix and returns them: `existing` when still valid,
	// otherwise new ones. Idempotent.
	EnsureTenantCredentials(ctx context.Context, tenantID, namespace, prefix string, existing *ArtifactCredentials) (ArtifactCredentials, error)
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// Stat reports whether key is an object (false, nil when it isn't --
	// e.g. a directory artifact, whose files are under key + "/").
	Stat(ctx context.Context, key string) (bool, int64, error)
	List(ctx context.Context, prefix string, max int) ([]string, error)
	// Copy copies an object server-side; Put writes a small object.
	Copy(ctx context.Context, src, dst string) error
	Put(ctx context.Context, key, contentType string, body []byte) error
	Bucket() string
	Region() string
	Endpoint() string
	Insecure() bool
}
