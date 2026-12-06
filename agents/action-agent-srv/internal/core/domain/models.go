package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type ActionType string

const (
	ActionScaleDeployment ActionType = "scale_deployment"
	ActionRestartPod      ActionType = "restart_pod"
	ActionCordonNode      ActionType = "cordon_node"
	ActionUncordonNode    ActionType = "uncordon_node"
	ActionDrainNode       ActionType = "drain_node"
	ActionRollback        ActionType = "rollback_deployment"
	ActionNotify          ActionType = "notify"
)

type ActionStatus string

const (
	ActionStatusPending   ActionStatus = "pending"
	ActionStatusExecuting ActionStatus = "executing"
	ActionStatusSuccess   ActionStatus = "success"
	ActionStatusFailed    ActionStatus = "failed"
	ActionStatusSkipped   ActionStatus = "skipped"
)

// ActionRequest is a directive received from the analysis-agent.
type ActionRequest struct {
	bun.BaseModel `bun:"table:action_requests,alias:ar"`

	ID          string       `bun:"id,pk"              json:"id"`
	ClusterID   string       `bun:"cluster_id,notnull" json:"cluster_id"`
	ResultID    string       `bun:"result_id,notnull"  json:"result_id"`
	DecisionID  string       `bun:"decision_id,notnull" json:"decision_id"`
	ActionType  ActionType   `bun:"action_type,notnull" json:"action_type"`
	TargetKind  string       `bun:"target_kind"        json:"target_kind"`
	TargetName  string       `bun:"target_name"        json:"target_name"`
	Namespace   string       `bun:"namespace"          json:"namespace"`
	Reason      string       `bun:"reason"             json:"reason"`
	Confidence  float64      `bun:"confidence"         json:"confidence"`
	AutoApprove bool         `bun:"auto_approve"       json:"auto_approve"`
	Status      ActionStatus `bun:"status,notnull"     json:"status"`
	Error       string       `bun:"error"              json:"error,omitempty"`
	ExecutedAt  *time.Time   `bun:"executed_at"        json:"executed_at,omitempty"`
	CompletedAt *time.Time   `bun:"completed_at"       json:"completed_at,omitempty"`
	CreatedAt   time.Time    `bun:"created_at,notnull" json:"created_at"`
}

// ActionOutcome is published to feedback-agent after execution.
type ActionOutcome struct {
	RequestID  string       `json:"request_id"`
	ClusterID  string       `json:"cluster_id"`
	DecisionID string       `json:"decision_id"`
	ActionType ActionType   `json:"action_type"`
	TargetKind string       `json:"target_kind"`
	TargetName string       `json:"target_name"`
	Namespace  string       `json:"namespace"`
	Status     ActionStatus `json:"status"`
	Error      string       `json:"error,omitempty"`
	ExecutedAt time.Time    `json:"executed_at"`
}

// DecisionMessage mirrors the analysis-agent decision publish payload.
type DecisionMessage struct {
	ResultID  string     `json:"result_id"`
	ClusterID string     `json:"cluster_id"`
	Timestamp time.Time  `json:"timestamp"`
	Result    AnalysisResult `json:"result"`
}

type AnalysisResult struct {
	ID        string     `json:"id"`
	ClusterID string     `json:"cluster_id"`
	Anomalies []Anomaly  `json:"anomalies"`
	Decisions []Decision `json:"decisions"`
	Summary   string     `json:"summary"`
}

type Anomaly struct {
	Metric   string  `json:"metric"`
	Value    float64 `json:"value"`
	Baseline float64 `json:"baseline"`
	ZScore   float64 `json:"z_score"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
}

type Decision struct {
	ID          string  `json:"id"`
	Type        string  `json:"type"`
	Target      Target  `json:"target"`
	Reason      string  `json:"reason"`
	Confidence  float64 `json:"confidence"`
	AutoApprove bool    `json:"auto_approve"`
	Severity    string  `json:"severity"`
}

type Target struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}
