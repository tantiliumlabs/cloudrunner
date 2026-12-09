package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// Severity levels for anomaly events.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// ActionType is the detector's suggested remedy. Since AG-9 it is only a
// hint passed to agent-runtime, which decides and proposes changes.
type ActionType string

const (
	ActionNotify          ActionType = "notify"
	ActionRestartPod      ActionType = "restart_pod"
	ActionCordonNode      ActionType = "cordon_node"
	ActionScaleDeployment ActionType = "scale_deployment"
)

// RemediationStatus tracks the lifecycle of a self-healing action.
type RemediationStatus string

const (
	RemediationPending RemediationStatus = "pending"
	// RemediationHandedOff: agent-runtime started an automatic run (RunID).
	RemediationHandedOff RemediationStatus = "handed_off"
	// RemediationSkipped: no run was started; Note says why (below the
	// severity threshold, a run already in progress, unknown owner, ...).
	RemediationSkipped RemediationStatus = "skipped"
	// RemediationFailed: the hand-off failed (ErrorMsg); it can be retried.
	RemediationFailed RemediationStatus = "failed"
	// Executing and Success are only on rows from before AG-9, when this
	// service acted on the cluster itself.
	RemediationExecuting RemediationStatus = "executing"
	RemediationSuccess   RemediationStatus = "success"
)

// AlertCondition is the comparison used in alert rules.
type AlertCondition string

const (
	ConditionGT       AlertCondition = "gt"
	ConditionLT       AlertCondition = "lt"
	ConditionZScoreGT AlertCondition = "z_score_gt"
)

// AnomalyEvent represents a detected anomaly in a cluster metric.
type AnomalyEvent struct {
	bun.BaseModel `bun:"table:anomaly.anomaly_events,alias:ae"`

	ID           string    `bun:"id,pk"         json:"id"`
	ClusterID    string    `bun:"cluster_id"    json:"cluster_id"`
	Metric       string    `bun:"metric"        json:"metric"`
	Value        float64   `bun:"value"         json:"value"`
	ZScore       float64   `bun:"z_score"       json:"z_score"`
	Baseline     float64   `bun:"baseline"      json:"baseline"`
	Severity     Severity  `bun:"severity"      json:"severity"`
	Namespace    string    `bun:"namespace"     json:"namespace"`
	Resource     string    `bun:"resource"      json:"resource"`
	Message      string    `bun:"message"       json:"message"`
	Acknowledged bool      `bun:"acknowledged"  json:"acknowledged"`
	HealingID    string    `bun:"healing_id"    json:"healing_id,omitempty"`
	DetectedAt   time.Time `bun:"detected_at"   json:"detected_at"`
}

// AlertRule defines a threshold that triggers an anomaly response.
type AlertRule struct {
	bun.BaseModel `bun:"table:anomaly.alert_rules,alias:ar"`

	ID          string         `bun:"id,pk"          json:"id"`
	ClusterID   string         `bun:"cluster_id"     json:"cluster_id"`
	Name        string         `bun:"name"           json:"name"`
	Metric      string         `bun:"metric"         json:"metric"`
	Condition   AlertCondition `bun:"condition"      json:"condition"`
	Threshold   float64        `bun:"threshold"      json:"threshold"`
	Severity    Severity       `bun:"severity"       json:"severity"`
	Action      ActionType     `bun:"action"         json:"action"`
	AutoExecute bool           `bun:"auto_execute"   json:"auto_execute"`
	Enabled     bool           `bun:"enabled"        json:"enabled"`
	CreatedAt   time.Time      `bun:"created_at"     json:"created_at"`
}

// RemediationLog tracks the result of a self-healing action.
type RemediationLog struct {
	bun.BaseModel `bun:"table:anomaly.remediation_logs,alias:rl"`

	ID          string            `bun:"id,pk"          json:"id"`
	AnomalyID   string            `bun:"anomaly_id"     json:"anomaly_id"`
	ClusterID   string            `bun:"cluster_id"     json:"cluster_id"`
	ActionType  ActionType        `bun:"action_type"    json:"action_type"`
	TargetKind  string            `bun:"target_kind"    json:"target_kind"`
	TargetName  string            `bun:"target_name"    json:"target_name"`
	Namespace   string            `bun:"namespace"      json:"namespace"`
	Status      RemediationStatus `bun:"status"         json:"status"`
	ErrorMsg    string            `bun:"error_msg"      json:"error_msg,omitempty"`
	RunID       string            `bun:"run_id"         json:"run_id,omitempty"`
	TenantID    string            `bun:"tenant_id"      json:"tenant_id,omitempty"`
	Note        string            `bun:"note"           json:"note,omitempty"`
	ExecutedAt  time.Time         `bun:"executed_at"    json:"executed_at"`
	CompletedAt *time.Time        `bun:"completed_at"   json:"completed_at,omitempty"`
}

// AnomalyStats is a summary of anomaly counts per severity for dashboard widgets.
type AnomalyStats struct {
	ClusterID string `json:"cluster_id"`
	Low       int    `json:"low"`
	Medium    int    `json:"medium"`
	High      int    `json:"high"`
	Critical  int    `json:"critical"`
	Total     int    `json:"total"`
}
