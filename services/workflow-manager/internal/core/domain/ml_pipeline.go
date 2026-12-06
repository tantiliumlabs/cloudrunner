package domain

import (
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// MLSpec is what an ML pipeline adds to the form model. The compute stages
// (prepare, validate, train, evaluate, HPO fan-out ...) are ordinary Steps
// running the tenant's images; MLSpec says which of their outputs are the
// model and its scorecard, how a new version is gated, and how it's
// deployed. The control stages it implies -- register, gate, deploy,
// canary analysis, promote -- are run by workflow-manager itself, never by
// tenant code (see the ML stage controller).
type MLSpec struct {
	Model MLModelSpec `json:"model"`
	// ModelArtifact is the trained model: an output artifact (file or
	// directory) of one step, copied into the registry on registration.
	ModelArtifact ArtifactSelector `json:"model_artifact"`
	// Scorecard is the evaluation result: a JSON object of metric name ->
	// number (eval_scorecard.json), output by the evaluation step.
	Scorecard ArtifactSelector `json:"scorecard"`
	Gate      GateSpec         `json:"gate"`
	Deploy    DeploySpec       `json:"deploy"`
	Tracking  TrackingSpec     `json:"tracking"`
}

// Model frameworks map to KServe serving runtimes.
const (
	FrameworkSKLearn     = "sklearn"
	FrameworkXGBoost     = "xgboost"
	FrameworkPyTorch     = "pytorch"
	FrameworkONNX        = "onnx"
	FrameworkTriton      = "triton"
	FrameworkHuggingFace = "huggingface" // LLMs (vLLM backend)
)

type MLModelSpec struct {
	// Name is the registry name, unique per tenant; versions accumulate
	// under it across runs (and across pipelines that share it).
	Name      string `json:"name"`
	Framework string `json:"framework"`
	// Task is free text shown in the registry, e.g. "classification" or
	// "text-generation".
	Task string `json:"task,omitempty"`
}

type ArtifactSelector struct {
	Step     string `json:"step"`
	Artifact string `json:"artifact"`
}

// GateSpec decides whether a registered version may be deployed. A failed
// gate never blocks registration -- the version is kept as "rejected", with
// its scorecard, for comparison.
type GateSpec struct {
	Metrics []MetricThreshold `json:"metrics,omitempty"`
	// CompareToChampion also requires every gated metric to be no worse
	// than the production version's by more than MaxRegression, a fraction
	// of the champion's value (0.01 = 1%) -- the champion/challenger
	// pattern.
	CompareToChampion bool    `json:"compare_to_champion,omitempty"`
	MaxRegression     float64 `json:"max_regression,omitempty"`
}

// MetricThreshold: scorecard[Name] Op Threshold, Op being ">=" or "<=".
// Latency is gated the same way, e.g. {p95_latency_ms <= 200}.
type MetricThreshold struct {
	Name      string  `json:"name"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
}

// DeploySpec is how a gated version reaches production (KServe on
// Knative). With Enabled false the pipeline stops after the gate.
type DeploySpec struct {
	Enabled bool `json:"enabled"`
	// Staging deploys to a staging InferenceService first (full traffic);
	// SmokeTestStep then names a step that tests it -- it runs after the
	// staging deploy, with KUBEOPERA_STAGING_URL set.
	Staging       bool   `json:"staging,omitempty"`
	SmokeTestStep string `json:"smoke_test_step,omitempty"`
	// RequireApproval pauses before production until someone with
	// models:promote approves.
	RequireApproval bool `json:"require_approval,omitempty"`
	// CanaryPercent of production traffic goes to the new version for
	// AnalysisMinutes; it's promoted when its 5xx share and p95 latency
	// stay under the limits, and rolled back otherwise. The first
	// deployment of a model has nothing to compare with and goes straight
	// to 100%.
	CanaryPercent   int     `json:"canary_percent,omitempty"`
	AnalysisMinutes int     `json:"analysis_minutes,omitempty"`
	MaxErrorRate    float64 `json:"max_error_rate,omitempty"` // 0..1
	MaxP95Ms        float64 `json:"max_p95_ms,omitempty"`
	// MinReplicas 0 lets Knative scale the model to zero when idle.
	MinReplicas int       `json:"min_replicas"`
	MaxReplicas int       `json:"max_replicas,omitempty"`
	Resources   Resources `json:"resources,omitempty"`
	// RuntimeVersion optionally pins the serving runtime image tag.
	RuntimeVersion string `json:"runtime_version,omitempty"`
}

type TrackingSpec struct {
	// MLflow gives every step MLFLOW_TRACKING_URI, the tenant's MLflow
	// credentials and MLFLOW_EXPERIMENT_NAME=<tenant>/<pipeline>.
	MLflow bool `json:"mlflow"`
}

// PyTorchJobStep is a kubeflow.org/v1 PyTorchJob: one master plus Workers
// worker replicas running the same image.
type PyTorchJobStep struct {
	Image         string    `json:"image"`
	Command       []string  `json:"command,omitempty"`
	Args          []string  `json:"args,omitempty"`
	Env           []EnvVar  `json:"env,omitempty"`
	Workers       int       `json:"workers"`
	GPUsPerWorker int       `json:"gpus_per_worker,omitempty"`
	Resources     Resources `json:"resources,omitempty"`
}

// ML control stages, in DAG order. Each is an Argo suspend node whose
// template is MLStageTemplate(stage); workflow-manager does the work and
// then resumes (or fails) the node.
const (
	StageRegister      = "register-model"
	StageGate          = "promotion-gate"
	StageDeployStaging = "deploy-staging"
	StageApprove       = "approve"
	StageDeployCanary  = "deploy-canary"
	StageAnalyze       = "analyze-canary"
	StagePromote       = "promote"
	StageFinalize      = "finalize" // exit handler: undo a canary a failed run left behind
)

// MLStageTemplatePrefix starts every control-stage template name.
const MLStageTemplatePrefix = "ml-stage-"

func MLStageTemplate(stage string) string { return MLStageTemplatePrefix + stage }

// MLStages lists the control stages a spec compiles to, in order.
func MLStages(ml *MLSpec) []string {
	if ml == nil {
		return nil
	}
	out := []string{StageRegister, StageGate}
	if ml.Deploy.Enabled {
		if ml.Deploy.Staging {
			out = append(out, StageDeployStaging)
		}
		if ml.Deploy.RequireApproval {
			out = append(out, StageApprove)
		}
		out = append(out, StageDeployCanary, StageAnalyze, StagePromote)
	}
	return append(out, StageFinalize)
}

// Model version states.
const (
	ModelRegistered = "registered" // copied into the registry, gate pending
	ModelCandidate  = "candidate"  // passed the gate
	ModelRejected   = "rejected"   // failed the gate (kept for comparison)
	ModelStaging    = "staging"
	ModelCanary     = "canary"
	ModelProduction = "production"
	ModelRolledBack = "rolled_back"
	ModelRetired    = "retired" // was production, replaced by a newer version
	ModelArchived   = "archived"
)

// MLModel is a registry entry: a named model and its versions.
type MLModel struct {
	bun.BaseModel `bun:"table:ml_models"`

	ID                string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID          string    `bun:"tenant_id,notnull" json:"tenant_id"`
	Name              string    `bun:"name,notnull" json:"name"`
	Framework         string    `bun:"framework,notnull" json:"framework"`
	Task              string    `bun:"task,notnull" json:"task,omitempty"`
	LatestVersion     int       `bun:"latest_version,notnull" json:"latest_version"`
	ProductionVersion *int      `bun:"production_version" json:"production_version,omitempty"`
	CreatedAt         time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt         time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// MLModelVersion is one immutable registered model. Its files live under
// URI (s3://<bucket>/models/<tenant>/<model>/v<N>/): model/, plus
// eval_scorecard.json and lineage.json next to it.
type MLModelVersion struct {
	bun.BaseModel `bun:"table:ml_model_versions"`

	ID         string             `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	ModelID    string             `bun:"model_id,type:uuid,notnull" json:"model_id"`
	TenantID   string             `bun:"tenant_id,notnull" json:"tenant_id"`
	Version    int                `bun:"version,notnull" json:"version"`
	Status     string             `bun:"status,notnull" json:"status"`
	URI        string             `bun:"uri,notnull" json:"uri"`
	Scorecard  map[string]float64 `bun:"scorecard,type:jsonb" json:"scorecard"`
	GateResult *GateResult        `bun:"gate_result,type:jsonb" json:"gate_result,omitempty"`
	Lineage    ModelLineage       `bun:"lineage,type:jsonb" json:"lineage"`
	// RunUID is the Workflow that registered it (one version per run).
	RunUID    string    `bun:"run_uid,notnull" json:"run_uid"`
	CreatedBy string    `bun:"created_by,notnull" json:"created_by"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// GateResult is the promotion gate's verdict on a version.
type GateResult struct {
	Passed  bool        `json:"passed"`
	Checks  []GateCheck `json:"checks"`
	Against *int        `json:"against_version,omitempty"` // the champion compared with
	At      time.Time   `json:"at"`
}

type GateCheck struct {
	Metric    string   `json:"metric"`
	Op        string   `json:"op"`
	Threshold float64  `json:"threshold"`
	Value     *float64 `json:"value,omitempty"`
	Champion  *float64 `json:"champion,omitempty"`
	Passed    bool     `json:"passed"`
	Reason    string   `json:"reason,omitempty"`
}

// ModelLineage is the full provenance of a version (also written to
// lineage.json beside it).
type ModelLineage struct {
	PipelineID      string            `json:"pipeline_id"`
	PipelineName    string            `json:"pipeline_name"`
	PipelineVersion int               `json:"pipeline_version"`
	ClusterID       string            `json:"cluster_id"`
	Namespace       string            `json:"namespace"`
	Workflow        string            `json:"workflow"`
	RunUID          string            `json:"run_uid"`
	GitCommit       string            `json:"git_commit,omitempty"`
	Parameters      map[string]string `json:"parameters,omitempty"`
	// Images are the container images of the run's compute steps.
	Images map[string]string `json:"images,omitempty"`
	// Inputs are the S3 keys of the artifacts the run's steps produced
	// (datasets, intermediate files).
	Artifacts        map[string]string `json:"artifacts,omitempty"`
	SourceArtifact   string            `json:"source_artifact"`
	MLflowExperiment string            `json:"mlflow_experiment,omitempty"`
	RegisteredAt     time.Time         `json:"registered_at"`
}

// Deployment environments.
const (
	EnvStaging    = "staging"
	EnvProduction = "production"
)

// Deployment states.
const (
	DeployProgressing = "progressing"
	DeployCanary      = "canary"
	DeployReady       = "ready"
	DeployRolledBack  = "rolled_back"
	DeployFailed      = "failed"
)

// MLDeployment is a model's InferenceService in one environment.
type MLDeployment struct {
	bun.BaseModel `bun:"table:ml_deployments"`

	ID        string `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	ModelID   string `bun:"model_id,type:uuid,notnull" json:"model_id"`
	TenantID  string `bun:"tenant_id,notnull" json:"tenant_id"`
	Env       string `bun:"env,notnull" json:"env"`
	Namespace string `bun:"namespace,notnull" json:"namespace"`
	Service   string `bun:"service,notnull" json:"service"` // InferenceService name
	// Version serves the stable traffic; CanaryVersion (while a canary is
	// in progress) gets CanaryPercent of it.
	Version       *int   `bun:"version" json:"version,omitempty"`
	CanaryVersion *int   `bun:"canary_version" json:"canary_version,omitempty"`
	CanaryPercent int    `bun:"canary_percent,notnull" json:"canary_percent"`
	Status        string `bun:"status,notnull" json:"status"`
	Message       string `bun:"message,notnull" json:"message,omitempty"`
	// Host is the public hostname; TokenHash the SHA-256 of its bearer
	// token (the token itself only lives in a Secret).
	Host      string `bun:"host,notnull" json:"host"`
	TokenHash string `bun:"token_hash,notnull" json:"-"`
	// RunUID is the run currently driving it (canary in progress).
	RunUID    string    `bun:"run_uid,notnull" json:"run_uid,omitempty"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// MLStageAction records a control stage the controller handled for a run:
// one row per (run, stage), so a restart or a leader change never repeats
// one (a version is registered once per run).
type MLStageAction struct {
	bun.BaseModel `bun:"table:ml_stage_actions"`

	RunUID  string            `bun:"run_uid,pk" json:"run_uid"`
	Stage   string            `bun:"stage,pk" json:"stage"`
	Result  string            `bun:"result,notnull" json:"result"` // running | succeeded | failed
	Detail  string            `bun:"detail,notnull" json:"detail,omitempty"`
	Outputs map[string]string `bun:"outputs,type:jsonb" json:"outputs,omitempty"`
	// State is stage-private progress (e.g. when a canary analysis started).
	State     map[string]string `bun:"state,type:jsonb" json:"state,omitempty"`
	CreatedAt time.Time         `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time         `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// TenantKey is the tenant's segment of storage prefixes and serving
// namespace names: its data namespace minus the prefix.
func TenantKey(dataNamespace string) string {
	return strings.TrimPrefix(dataNamespace, DataNamespacePrefix)
}

// ModelPrefix is where a tenant's registered models live. Only
// workflow-manager writes it; the tenant's storage user can only read.
func ModelPrefix(dataNamespace string) string { return "models/" + TenantKey(dataNamespace) + "/" }

// MLScratchPrefix holds a tenant's checkpoints and ML datasets (read-write
// for the tenant, expired by a bucket lifecycle rule).
func MLScratchPrefix(dataNamespace string) string { return "ml/" + TenantKey(dataNamespace) + "/" }

// ServeNamespacePrefix starts every tenant serving namespace.
const ServeNamespacePrefix = "kubeopera-serve-"

// ServeNamespace is the tenant's model-serving namespace. Separate from
// its data namespace so training can't reach production endpoints.
func ServeNamespace(dataNamespace string) string {
	return ServeNamespacePrefix + TenantKey(dataNamespace)
}
