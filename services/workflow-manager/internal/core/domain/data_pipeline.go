package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"time"

	"github.com/uptrace/bun"
)

// Pipeline authoring modes. A form pipeline is compiled from its
// PipelineSpec; a yaml pipeline's WorkflowTemplate is the tenant's own YAML,
// forced and validated server-side. Switching form → yaml is one-way in the
// UI (the YAML can express things the form can't).
const (
	ModeForm = "form"
	ModeYAML = "yaml"
)

// Pipeline types. Both share versions, schedules, triggers, Git sync,
// notifications and secrets; an ML pipeline's spec also carries an MLSpec,
// which adds the model-registry, promotion-gate and deployment stages.
const (
	PipelineTypeData = "data"
	PipelineTypeML   = "ml"
)

// DataPipeline is a tenant's data-engineering pipeline. Its runnable
// definition lives in immutable DataPipelineVersion rows; CurrentVersion is
// the one new runs and the schedule use.
type DataPipeline struct {
	bun.BaseModel `bun:"table:data_pipelines"`

	ID                string `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID          string `bun:"tenant_id,notnull" json:"tenant_id"`
	Name              string `bun:"name,notnull" json:"name"`
	Description       string `bun:"description,notnull" json:"description"`
	Mode              string `bun:"mode,notnull" json:"mode"`
	Type              string `bun:"type,notnull" json:"type"`
	Namespace         string `bun:"namespace,notnull" json:"namespace"`
	CurrentVersion    int    `bun:"current_version,notnull" json:"current_version"`
	Schedule          string `bun:"schedule,notnull" json:"schedule"`
	Timezone          string `bun:"timezone,notnull" json:"timezone"`
	ConcurrencyPolicy string `bun:"concurrency_policy,notnull" json:"concurrency_policy"`
	SchedulePaused    bool   `bun:"schedule_paused,notnull" json:"schedule_paused"`

	// Event triggers (Argo Events) and run notifications are settings of
	// the pipeline, not of a version: changing them doesn't change what
	// runs, and every version uses them.
	Triggers      []EventTrigger     `bun:"triggers,type:jsonb" json:"triggers"`
	Notifications []NotificationRule `bun:"notifications,type:jsonb" json:"notifications"`

	// Source is where the definition comes from: SourceUI (the wizard or
	// YAML editor) or SourceGit (a file in the tenant's repository, synced
	// into new versions on every change).
	Source    string         `bun:"source,notnull" json:"source"`
	Git       *GitSource     `bun:"git,type:jsonb" json:"git,omitempty"`
	GitStatus *GitSyncStatus `bun:"git_status,type:jsonb" json:"git_status,omitempty"`

	CreatedBy string    `bun:"created_by,notnull" json:"created_by"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// DataPipelineVersion is one immutable revision. Spec is set for form
// pipelines (nil in yaml mode); RenderedYAML is always the exact
// WorkflowTemplate applied as TemplateName.
type DataPipelineVersion struct {
	bun.BaseModel `bun:"table:data_pipeline_versions"`

	ID           string        `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	PipelineID   string        `bun:"pipeline_id,type:uuid,notnull" json:"pipeline_id"`
	Version      int           `bun:"version,notnull" json:"version"`
	Mode         string        `bun:"mode,notnull" json:"mode"`
	Spec         *PipelineSpec `bun:"spec,type:jsonb" json:"spec,omitempty"`
	RenderedYAML string        `bun:"rendered_yaml,notnull" json:"rendered_yaml"`
	TemplateName string        `bun:"template_name,notnull" json:"template_name"`
	Comment      string        `bun:"comment,notnull" json:"comment,omitempty"`
	CreatedBy    string        `bun:"created_by,notnull" json:"created_by"`
	CreatedAt    time.Time     `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

// Definition sources.
const (
	SourceUI  = "ui"
	SourceGit = "git"
)

// GitSource is a pipeline definition file in a tenant repository: a
// KubeOpera DataPipeline document (form model) or an Argo WorkflowTemplate.
type GitSource struct {
	Provider   string `json:"provider"`   // github | gitlab
	Repository string `json:"repository"` // owner/repo (GitLab: group/project)
	Branch     string `json:"branch"`
	Path       string `json:"path"`
	// Secret names a data secret with key GIT_TOKEN; empty for public repos.
	Secret string `json:"secret,omitempty"`
}

// GitSyncStatus is the last sync of a Git-sourced pipeline.
type GitSyncStatus struct {
	Commit   string     `json:"commit,omitempty"`
	Message  string     `json:"message,omitempty"`
	SyncedAt *time.Time `json:"synced_at,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// Trigger types (Argo Events event sources).
const (
	TriggerWebhook = "webhook"
	TriggerSQS     = "sqs"
	TriggerKafka   = "kafka"
)

// EventTrigger starts a run when an event arrives. Each becomes an event
// in the pipeline's Argo Events EventSource and a trigger in its Sensor.
type EventTrigger struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// SQS: an S3 "object created" notification queue (or any queue). The
	// secret holds AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY.
	SQS *SQSTrigger `json:"sqs,omitempty"`
	// Kafka: a topic; the secret (optional) holds KAFKA_USERNAME /
	// KAFKA_PASSWORD for SASL.
	Kafka *KafkaTrigger `json:"kafka,omitempty"`
	// Parameters copies event fields into the run's parameters.
	Parameters []TriggerParameter `json:"parameters,omitempty"`
}

type SQSTrigger struct {
	Queue  string `json:"queue"`
	Region string `json:"region"`
	Secret string `json:"secret"`
	// KeyFilter is a regular expression an S3 event's object key must
	// match (body.Records.0.s3.object.key); empty = every message.
	KeyFilter string `json:"key_filter,omitempty"`
}

type KafkaTrigger struct {
	Brokers       []string `json:"brokers"`
	Topic         string   `json:"topic"`
	ConsumerGroup string   `json:"consumer_group,omitempty"`
	TLS           bool     `json:"tls,omitempty"`
	Secret        string   `json:"secret,omitempty"`
	SASLMechanism string   `json:"sasl_mechanism,omitempty"` // PLAIN | SCRAM-SHA-256 | SCRAM-SHA-512
}

// TriggerParameter sets a pipeline parameter from the event, e.g.
// {name: "object-key", path: "body.Records.0.s3.object.key"}.
type TriggerParameter struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Notification channels.
const (
	NotifySlack     = "slack"
	NotifyPagerDuty = "pagerduty"
)

// NotificationRule sends a message when a run finishes. The secret holds
// SLACK_WEBHOOK_URL (slack) or PAGERDUTY_ROUTING_KEY (pagerduty). On is
// "failed" and/or "succeeded"; PagerDuty incidents raised on failure are
// resolved by the pipeline's next success either way.
type NotificationRule struct {
	Type   string   `json:"type"`
	Secret string   `json:"secret"`
	On     []string `json:"on"`
}

// PipelineSpec is the form model: what the wizard edits and Compile turns
// into a WorkflowTemplate (a DAG with one container template per step).
type PipelineSpec struct {
	Parameters            []Parameter `json:"parameters,omitempty"`
	Steps                 []Step      `json:"steps"`
	FailFast              *bool       `json:"fail_fast,omitempty"`
	Parallelism           int         `json:"parallelism,omitempty"`
	ActiveDeadlineSeconds int         `json:"active_deadline_seconds,omitempty"`
	// ML is set on (and only on) ML pipelines.
	ML *MLSpec `json:"ml,omitempty"`
}

type Parameter struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// Step kinds.
const (
	StepContainer  = "container"
	StepSpark      = "spark"
	StepPyTorchJob = "pytorchjob" // ML pipelines only
)

type Step struct {
	Name string `json:"name"`
	// Kind is StepContainer (default) or StepSpark: a SparkApplication run
	// by the Spark Operator, which the step waits for.
	Kind  string     `json:"kind,omitempty"`
	Spark *SparkStep `json:"spark,omitempty"`
	// SparkSubmit runs a container step with the namespace's Spark
	// submitter identity, so `spark-submit --master k8s://...
	// --deploy-mode cluster` can create its driver pod.
	SparkSubmit bool `json:"spark_submit,omitempty"`

	Image           string           `json:"image"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	Env             []EnvVar         `json:"env,omitempty"`
	SecretRefs      []string         `json:"secret_refs,omitempty"`
	Dependencies    []string         `json:"dependencies,omitempty"`
	InputArtifacts  []InputArtifact  `json:"input_artifacts,omitempty"`
	OutputArtifacts []OutputArtifact `json:"output_artifacts,omitempty"`
	Retry           *RetryPolicy     `json:"retry,omitempty"`
	Resources       Resources        `json:"resources,omitempty"`
	TimeoutSeconds  int              `json:"timeout_seconds,omitempty"`
	FanOut          *FanOut          `json:"fan_out,omitempty"`

	// ML pipelines only.
	//
	// PyTorchJob runs distributed training through the Kubeflow Training
	// Operator (Kind StepPyTorchJob); the step waits for the job.
	PyTorchJob *PyTorchJobStep `json:"pytorchjob,omitempty"`
	// Checkpoint gives the step the tenant's ML storage credentials and
	// KUBEOPERA_CHECKPOINT_URI, a per-run S3 prefix to save and resume
	// from -- GPU nodes are spot instances and can be reclaimed mid-run.
	Checkpoint bool `json:"checkpoint,omitempty"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// InputArtifact pulls an output artifact of an upstream step (which must be
// a direct dependency) into Path.
type InputArtifact struct {
	Name         string `json:"name"`
	FromStep     string `json:"from_step"`
	FromArtifact string `json:"from_artifact"`
	Path         string `json:"path"`
}

type OutputArtifact struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type RetryPolicy struct {
	Limit   int      `json:"limit"`
	Policy  string   `json:"policy,omitempty"` // Always | OnFailure | OnError | OnTransientError
	Backoff *Backoff `json:"backoff,omitempty"`
}

type Backoff struct {
	Duration    string `json:"duration,omitempty"`
	Factor      int    `json:"factor,omitempty"`
	MaxDuration string `json:"max_duration,omitempty"`
}

type Resources struct {
	CPURequest    string `json:"cpu_request,omitempty"`
	MemoryRequest string `json:"memory_request,omitempty"`
	CPULimit      string `json:"cpu_limit,omitempty"`
	MemoryLimit   string `json:"memory_limit,omitempty"`
	// GPU is the number of NVIDIA GPUs (ML pipelines only). A GPU step is
	// scheduled on the GPU node pool.
	GPU int `json:"gpu,omitempty"`
}

// SparkStep is a SparkApplication (sparkoperator.k8s.io/v1beta2).
type SparkStep struct {
	Type                string            `json:"type"` // Python | Scala | Java | R
	Image               string            `json:"image"`
	MainApplicationFile string            `json:"main_application_file"`
	MainClass           string            `json:"main_class,omitempty"`
	Arguments           []string          `json:"arguments,omitempty"`
	SparkVersion        string            `json:"spark_version"`
	SparkConf           map[string]string `json:"spark_conf,omitempty"`
	DriverCores         int               `json:"driver_cores,omitempty"`
	DriverMemory        string            `json:"driver_memory,omitempty"`
	ExecutorInstances   int               `json:"executor_instances,omitempty"`
	ExecutorCores       int               `json:"executor_cores,omitempty"`
	ExecutorMemory      string            `json:"executor_memory,omitempty"`
}

// FanOut runs the step once per item: either a fixed list, or the JSON list
// a direct-dependency step printed to stdout (Argo's withParam). Inside the
// step, {{item}} is the current item.
type FanOut struct {
	Items    []string `json:"items,omitempty"`
	FromStep string   `json:"from_step,omitempty"`
}

// TenantDataNamespace is a tenant's provisioned data namespace on the host.
type TenantDataNamespace struct {
	bun.BaseModel `bun:"table:tenant_data_namespaces"`

	TenantID     string    `bun:"tenant_id,pk" json:"tenant_id"`
	Namespace    string    `bun:"namespace,notnull" json:"namespace"`
	StorageKeyID string    `bun:"storage_key_id,notnull" json:"-"`
	SpecVersion  int       `bun:"spec_version,notnull" json:"spec_version"`
	Status       string    `bun:"status,notnull" json:"status"`
	Error        string    `bun:"error,notnull" json:"error,omitempty"`
	CreatedAt    time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt    time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// DataSecret records a tenant secret's name and key names. Values only ever
// live in the Kubernetes Secret (ds-<name>) -- write-only from the API.
type DataSecret struct {
	bun.BaseModel `bun:"table:data_secrets"`

	ID        string    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID  string    `bun:"tenant_id,notnull" json:"tenant_id"`
	Name      string    `bun:"name,notnull" json:"name"`
	Keys      []string  `bun:"keys,type:jsonb" json:"keys"`
	CreatedBy string    `bun:"created_by,notnull" json:"created_by"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// SecretObjectName is the Kubernetes Secret behind a DataSecret. The prefix
// keeps tenant secrets apart from the namespace's own (artifact-creds).
func SecretObjectName(name string) string { return "ds-" + name }

// DataNamespacePrefix is how every tenant data namespace starts; the
// provisioner refuses to touch any namespace without it.
const DataNamespacePrefix = "kubeopera-data-"

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// TenantNamespace maps a tenant ID to its data namespace. IDs that aren't a
// short DNS label (uppercase, too long, odd characters) are hashed, so the
// mapping is total and stable.
func TenantNamespace(tenantID string) string {
	if len(tenantID) <= 48 && dnsLabel.MatchString(tenantID) {
		return DataNamespacePrefix + tenantID
	}
	sum := sha256.Sum256([]byte(tenantID))
	return DataNamespacePrefix + "t" + hex.EncodeToString(sum[:])[:24]
}
