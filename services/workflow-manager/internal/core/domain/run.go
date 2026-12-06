package domain

import (
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// Source classifies where a Workflow came from, which decides who may act
// on it from the Workflows view.
type Source string

const (
	// SourceDataPipeline: submitted by this service from a tenant's data
	// pipeline, in that tenant's kubeopera-data-<tenant> namespace.
	SourceDataPipeline Source = "data_pipeline"
	// SourceCI: a KubeOpera CI/CD run in the host's kubeopera-builds
	// namespace. Read-only here -- cicd-gateway owns its lifecycle.
	SourceCI Source = "ci"
	// SourceExternal: anything else Argo runs on a watched cluster.
	SourceExternal Source = "external"
)

// Argo Workflow phases (status.phase).
const (
	PhasePending   = "Pending"
	PhaseRunning   = "Running"
	PhaseSucceeded = "Succeeded"
	PhaseFailed    = "Failed"
	PhaseError     = "Error"
)

func IsTerminalPhase(p string) bool {
	return p == PhaseSucceeded || p == PhaseFailed || p == PhaseError
}

// WorkflowRecord is the normalized, cluster-tagged copy of one Argo
// Workflow, kept in workflow_runs. Live clusters stay the source of truth
// while a run is in progress (the watcher rewrites the row on every
// change); once the Workflow is garbage-collected the row is its history.
type WorkflowRecord struct {
	bun.BaseModel `bun:"table:workflow_runs"`

	ID        string  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	ClusterID string  `bun:"cluster_id,notnull" json:"cluster_id"`
	Region    string  `bun:"region,notnull" json:"region"`
	Provider  string  `bun:"provider,notnull" json:"provider"`
	Namespace string  `bun:"namespace,notnull" json:"namespace"`
	Name      string  `bun:"name,notnull" json:"name"`
	UID       string  `bun:"uid,notnull" json:"uid"`
	TenantID  *string `bun:"tenant_id" json:"tenant_id,omitempty"`
	Source    Source  `bun:"source,notnull" json:"source"`

	DataPipelineID      *string `bun:"data_pipeline_id" json:"data_pipeline_id,omitempty"`
	DataPipelineVersion *int    `bun:"data_pipeline_version" json:"data_pipeline_version,omitempty"`
	TemplateRef         string  `bun:"template_ref,notnull" json:"template_ref"`
	CronWorkflow        string  `bun:"cron_workflow,notnull" json:"cron_workflow,omitempty"`

	Phase      string     `bun:"phase,notnull" json:"phase"`
	Message    string     `bun:"message,notnull" json:"message,omitempty"`
	Progress   string     `bun:"progress,notnull" json:"progress,omitempty"`
	Shutdown   string     `bun:"shutdown,notnull" json:"shutdown,omitempty"`
	StartedAt  *time.Time `bun:"started_at" json:"started_at,omitempty"`
	FinishedAt *time.Time `bun:"finished_at" json:"finished_at,omitempty"`

	Parameters  map[string]string `bun:"parameters,type:jsonb" json:"parameters,omitempty"`
	Labels      map[string]string `bun:"labels,type:jsonb" json:"labels,omitempty"`
	DAGSnapshot []DAGNode         `bun:"dag_snapshot,type:jsonb" json:"dag_snapshot,omitempty"`
	// ResourcesDuration is Argo's status.resourcesDuration: resource-seconds
	// used per resource (cpu, memory in 100Mi units, nvidia.com/gpu).
	ResourcesDuration map[string]int64 `bun:"resources_duration,type:jsonb" json:"resources_duration,omitempty"`

	DeletedFromClusterAt *time.Time `bun:"deleted_from_cluster_at" json:"deleted_from_cluster_at,omitempty"`
	CreatedAt            time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt            time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`

	// ResourceVersion is the watcher's change detector; never stored.
	ResourceVersion string `bun:"-" json:"-"`
}

// DAGNode is one entry of status.nodes -- what the graph view draws.
type DAGNode struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	DisplayName  string            `json:"display_name"`
	TemplateName string            `json:"template_name,omitempty"`
	Type         string            `json:"type"`
	Phase        string            `json:"phase"`
	Message      string            `json:"message,omitempty"`
	BoundaryID   string            `json:"boundary_id,omitempty"`
	Children     []string          `json:"children,omitempty"`
	StartedAt    *time.Time        `json:"started_at,omitempty"`
	FinishedAt   *time.Time        `json:"finished_at,omitempty"`
	ExitCode     *int              `json:"exit_code,omitempty"`
	Progress     string            `json:"progress,omitempty"`
	Inputs       map[string]string `json:"inputs,omitempty"`
	Outputs      map[string]string `json:"outputs,omitempty"`
	Artifacts    []ArtifactRef     `json:"artifacts,omitempty"`
}

// ArtifactRef is an output artifact as Argo recorded it. Key is the object
// key in the artifact repository (S3); empty for non-S3 artifacts.
type ArtifactRef struct {
	Name string `json:"name"`
	Key  string `json:"key,omitempty"`
}

// LogsArtifactName is the artifact Argo writes a pod's archived logs to
// (archiveLogs: true).
const LogsArtifactName = "main-logs"

// RunEvent is what the watcher NOTIFYs and the stream pushes: the list
// row's fields, minus the DAG (the detail view refetches on an event for
// its run).
type RunEvent struct {
	ID                 string     `json:"id"`
	ClusterID          string     `json:"cluster_id"`
	Region             string     `json:"region"`
	Provider           string     `json:"provider"`
	Namespace          string     `json:"namespace"`
	Name               string     `json:"name"`
	TenantID           *string    `json:"tenant_id,omitempty"`
	Source             Source     `json:"source"`
	DataPipelineID     *string    `json:"data_pipeline_id,omitempty"`
	TemplateRef        string     `json:"template_ref"`
	Phase              string     `json:"phase"`
	Message            string     `json:"message,omitempty"`
	Progress           string     `json:"progress,omitempty"`
	StartedAt          *time.Time `json:"started_at,omitempty"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	DeletedFromCluster bool       `json:"deleted_from_cluster,omitempty"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

const maxEventMessage = 300

func (r *WorkflowRecord) Event() RunEvent {
	msg := r.Message
	if len(msg) > maxEventMessage {
		msg = msg[:maxEventMessage] + "…"
	}
	return RunEvent{
		ID: r.ID, ClusterID: r.ClusterID, Region: r.Region, Provider: r.Provider,
		Namespace: r.Namespace, Name: r.Name, TenantID: r.TenantID, Source: r.Source,
		DataPipelineID: r.DataPipelineID, TemplateRef: r.TemplateRef, Phase: r.Phase,
		Message: msg, Progress: r.Progress, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		DeletedFromCluster: r.DeletedFromClusterAt != nil, UpdatedAt: r.UpdatedAt,
	}
}

// RunFilter narrows ListRuns / Summary. Zero values mean "any".
type RunFilter struct {
	ClusterID      string
	Region         string
	Provider       string
	Namespace      string
	Phases         []string
	Source         Source
	TemplateRef    string
	DataPipelineID string
	Query          string
	Since          *time.Time
	Page           int
	Limit          int
}

// RunSummary backs the Workflows tiles and the dashboards' failed-run card.
type RunSummary struct {
	Total       int            `json:"total"`
	Running     int            `json:"running"`
	Pending     int            `json:"pending"`
	Succeeded   int            `json:"succeeded"`
	Failed      int            `json:"failed"`
	Failed24h   int            `json:"failed_24h"`
	SuccessRate float64        `json:"success_rate"`
	ByCluster   map[string]int `json:"by_cluster,omitempty"`
}

// WorkflowAction is the audit row for every write against a run.
type WorkflowAction struct {
	bun.BaseModel `bun:"table:workflow_actions"`

	ID          string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	ClusterID   string    `bun:"cluster_id,notnull" json:"cluster_id"`
	Namespace   string    `bun:"namespace,notnull" json:"namespace"`
	Name        string    `bun:"name,notnull" json:"name"`
	Action      string    `bun:"action,notnull" json:"action"`
	TenantID    string    `bun:"tenant_id,notnull" json:"tenant_id,omitempty"`
	ActorUserID string    `bun:"actor_user_id,notnull" json:"actor_user_id"`
	ActorEmail  string    `bun:"actor_email,notnull" json:"actor_email"`
	Result      string    `bun:"result,notnull" json:"result"`
	Detail      string    `bun:"detail,notnull" json:"detail,omitempty"`
	CreatedAt   time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

// Action names recorded in workflow_actions.
const (
	ActionRetry     = "retry"
	ActionResubmit  = "resubmit"
	ActionStop      = "stop"
	ActionTerminate = "terminate"
	ActionSubmit    = "submit"
	ActionRun       = "run"
)

// AccessGrant gives a tenant visibility of (and, unless viewer, actions on)
// one namespace of one watched cluster -- the "team → (cluster, namespace)"
// mapping, keyed on tenant since KubeOpera has no team concept.
type AccessGrant struct {
	bun.BaseModel `bun:"table:workflow_access_grants"`

	ID        string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID  string    `bun:"tenant_id,notnull" json:"tenant_id"`
	ClusterID string    `bun:"cluster_id,notnull" json:"cluster_id"`
	Namespace string    `bun:"namespace,notnull" json:"namespace"`
	GrantedBy string    `bun:"granted_by,notnull" json:"granted_by"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

// CINamespace is where the host's CI/CD controller runs KubeOpera pipeline
// Workflows (build-service, fluxcd apps/argo-ci).
const CINamespace = "kubeopera-builds"

// ArtifactPrefix is a tenant data namespace's key prefix in the artifact
// bucket. Derived from the namespace (always a DNS label) rather than the
// raw tenant ID, and the only prefix the tenant's IAM user can touch.
func ArtifactPrefix(namespace string) string {
	return "tenants/" + strings.TrimPrefix(namespace, DataNamespacePrefix) + "/"
}
