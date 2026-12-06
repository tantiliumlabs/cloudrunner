package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// Severity levels.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// IncidentStatus tracks the lifecycle of an incident.
type IncidentStatus string

const (
	StatusOpen          IncidentStatus = "open"
	StatusInvestigating IncidentStatus = "investigating"
	StatusMitigating    IncidentStatus = "mitigating"
	StatusResolved      IncidentStatus = "resolved"
)

// IncidentCategory classifies the root cause domain.
type IncidentCategory string

const (
	CategoryNodeFailure IncidentCategory = "node_failure"
	CategoryPodCrash    IncidentCategory = "pod_crash"
	CategorySecurity    IncidentCategory = "security"
	CategoryPerformance IncidentCategory = "performance"
)

// Incident is a detected operational event that requires attention.
type Incident struct {
	bun.BaseModel `bun:"table:incidents.incidents,alias:i"`

	ID              string           `bun:"id,pk"             json:"id"`
	ClusterID       string           `bun:"cluster_id"        json:"cluster_id"`
	Title           string           `bun:"title"             json:"title"`
	Description     string           `bun:"description"       json:"description"`
	Severity        Severity         `bun:"severity"          json:"severity"`
	Status          IncidentStatus   `bun:"status"            json:"status"`
	Category        IncidentCategory `bun:"category"          json:"category"`
	AffectedService string           `bun:"affected_service"  json:"affected_service"`
	Namespace       string           `bun:"namespace"         json:"namespace"`
	SourceEventIDs  []string         `bun:"source_event_ids,array" json:"source_event_ids"`
	RunbookID       string           `bun:"runbook_id"        json:"runbook_id,omitempty"`
	AssignedTo      string           `bun:"assigned_to"       json:"assigned_to,omitempty"`
	PostMortemURL   string           `bun:"post_mortem_url"   json:"post_mortem_url,omitempty"`
	MTTRSecs        int64            `bun:"mttr_secs"         json:"mttr_secs,omitempty"`
	CreatedAt       time.Time        `bun:"created_at"        json:"created_at"`
	AcknowledgedAt  *time.Time       `bun:"acknowledged_at"   json:"acknowledged_at,omitempty"`
	MitigatedAt     *time.Time       `bun:"mitigated_at"      json:"mitigated_at,omitempty"`
	ResolvedAt      *time.Time       `bun:"resolved_at"       json:"resolved_at,omitempty"`

	// Set on incidents about one tenant app (see AppSignalService); empty
	// on every other incident.
	AppID           string     `bun:"app_id"                json:"app_id,omitempty"`
	AppName         string     `bun:"app_name"              json:"app_name,omitempty"`
	TenantID        string     `bun:"tenant_id"             json:"tenant_id,omitempty"`
	CloudSpaceID    string     `bun:"cloud_space_id"        json:"cloud_space_id,omitempty"`
	Summary         string     `bun:"summary"               json:"summary,omitempty"`
	SummaryEvidence []Evidence `bun:"summary_evidence,type:jsonb" json:"summary_evidence,omitempty"`
}

// Evidence backs a statement about an incident with something checkable.
type Evidence struct {
	Kind  string `json:"kind"`  // instance | image | replicas | change
	Label string `json:"label"` // shown to the tenant
	Ref   string `json:"ref"`   // e.g. pod/<namespace>/<name>, deploy/<event id>
	URL   string `json:"url,omitempty"`
}

// AppChange is one change to a tenant app, from kubeopera-api's
// app.deployed.
type AppChange struct {
	bun.BaseModel `bun:"table:incidents.app_changes,alias:ac"`

	EventID      string    `bun:"event_id,pk"    json:"event_id"`
	AppID        string    `bun:"app_id"         json:"app_id"`
	AppName      string    `bun:"app_name"       json:"app_name"`
	TenantID     string    `bun:"tenant_id"      json:"tenant_id"`
	CloudSpaceID string    `bun:"cloud_space_id" json:"cloud_space_id"`
	Kind         string    `bun:"kind"           json:"kind"` // create|update|rollback|scale|image|delete
	Version      string    `bun:"version"        json:"version,omitempty"`
	Image        string    `bun:"image"          json:"image,omitempty"`
	CommitSHA    string    `bun:"commit_sha"     json:"commit,omitempty"`
	ActorEmail   string    `bun:"actor_email"    json:"actor_email,omitempty"`
	OccurredAt   time.Time `bun:"occurred_at"    json:"occurred_at"`
}

// IncidentEvent is an entry in the incident timeline.
type IncidentEvent struct {
	bun.BaseModel `bun:"table:incidents.incident_events,alias:ie"`

	ID         string                 `bun:"id,pk"        json:"id"`
	IncidentID string                 `bun:"incident_id"  json:"incident_id"`
	EventType  string                 `bun:"event_type"   json:"event_type"` // created|acknowledged|runbook_started|escalated|resolved|signal|change
	Message    string                 `bun:"message"      json:"message"`
	Author     string                 `bun:"author"       json:"author"` // system | user-email
	Metadata   map[string]interface{} `bun:"metadata,json" json:"metadata,omitempty"`
	OccurredAt time.Time              `bun:"occurred_at"  json:"occurred_at"`
}

// RunbookStepType categorizes the kind of action a step performs.
type RunbookStepType string

const (
	StepKubectl RunbookStepType = "kubectl"
	StepHTTP    RunbookStepType = "http"
	StepNotify  RunbookStepType = "notify"
	StepWait    RunbookStepType = "wait"
)

// RunbookStep defines a single automated action in a runbook.
type RunbookStep struct {
	Order           int             `json:"order"`
	Name            string          `json:"name"`
	Type            RunbookStepType `json:"type"`
	Command         string          `json:"command,omitempty"`
	URL             string          `json:"url,omitempty"`
	Method          string          `json:"method,omitempty"`
	Payload         string          `json:"payload,omitempty"`
	TimeoutSecs     int             `json:"timeout_secs,omitempty"`
	ContinueOnError bool            `json:"continue_on_error,omitempty"`
}

// Runbook is a sequence of automated remediation steps.
type Runbook struct {
	bun.BaseModel `bun:"table:incidents.runbooks,alias:rb"`

	ID          string           `bun:"id,pk"          json:"id"`
	ClusterID   string           `bun:"cluster_id"     json:"cluster_id"`
	Name        string           `bun:"name"           json:"name"`
	Category    IncidentCategory `bun:"category"       json:"category"`
	Description string           `bun:"description"    json:"description"`
	Steps       []RunbookStep    `bun:"steps,json"     json:"steps"`
	AutoExecute bool             `bun:"auto_execute"   json:"auto_execute"`
	CreatedAt   time.Time        `bun:"created_at"     json:"created_at"`
}

// IncidentMetrics aggregates SRE metrics for the dashboard.
type IncidentMetrics struct {
	OpenCount     int     `json:"open_count"`
	CriticalCount int     `json:"critical_count"`
	AvgMTTRSecs   float64 `json:"avg_mttr_secs"`
	TotalResolved int     `json:"total_resolved"`
}

// ExecutionStatus tracks the progress of a RunbookExecution.
type ExecutionStatus string

const (
	ExecStatusPending ExecutionStatus = "pending"
	ExecStatusRunning ExecutionStatus = "running"
	ExecStatusSuccess ExecutionStatus = "success"
	ExecStatusFailed  ExecutionStatus = "failed"
)

// StepResult records the outcome of a single runbook step.
type StepResult struct {
	Order      int        `json:"order"`
	Name       string     `json:"name"`
	Status     string     `json:"status"` // pending|running|success|failed
	Output     string     `json:"output"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// RunbookExecution records a single execution run of a Runbook against an Incident.
type RunbookExecution struct {
	bun.BaseModel `bun:"table:incidents.runbook_executions,alias:re"`

	ID          string          `bun:"id,pk"          json:"id"`
	IncidentID  string          `bun:"incident_id"    json:"incident_id"`
	RunbookID   string          `bun:"runbook_id"     json:"runbook_id"`
	Status      ExecutionStatus `bun:"status"         json:"status"`
	StepResults []StepResult    `bun:"step_results,json" json:"step_results"`
	StartedBy   string          `bun:"started_by"     json:"started_by"`
	Error       string          `bun:"error"          json:"error,omitempty"`
	StartedAt   time.Time       `bun:"started_at"     json:"started_at"`
	FinishedAt  *time.Time      `bun:"finished_at"    json:"finished_at,omitempty"`
}

// PostIncidentReport is an AI-generated post-mortem summary.
type PostIncidentReport struct {
	bun.BaseModel `bun:"table:incidents.post_incident_reports,alias:pir"`

	ID          string    `bun:"id,pk"            json:"id"`
	IncidentID  string    `bun:"incident_id"      json:"incident_id"`
	Summary     string    `bun:"summary"          json:"summary"`
	RootCause   string    `bun:"root_cause"       json:"root_cause"`
	Impact      string    `bun:"impact"           json:"impact"`
	ActionItems []string  `bun:"action_items,json" json:"action_items"`
	GeneratedAt time.Time `bun:"generated_at"     json:"generated_at"`
}
