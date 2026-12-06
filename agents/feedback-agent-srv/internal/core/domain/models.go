package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// OutcomeRecord persists action outcomes for trend analysis.
type OutcomeRecord struct {
	bun.BaseModel `bun:"table:outcome_records,alias:or"`

	ID          string    `bun:"id,pk"              json:"id"`
	ClusterID   string    `bun:"cluster_id,notnull" json:"cluster_id"`
	RequestID   string    `bun:"request_id,notnull" json:"request_id"`
	DecisionID  string    `bun:"decision_id,notnull" json:"decision_id"`
	ActionType  string    `bun:"action_type,notnull" json:"action_type"`
	TargetKind  string    `bun:"target_kind"        json:"target_kind"`
	TargetName  string    `bun:"target_name"        json:"target_name"`
	Namespace   string    `bun:"namespace"          json:"namespace"`
	Status      string    `bun:"status,notnull"     json:"status"`
	Error       string    `bun:"error"              json:"error,omitempty"`
	Effective   *bool     `bun:"effective"          json:"effective,omitempty"` // nil until validated
	ValidatedAt *time.Time `bun:"validated_at"      json:"validated_at,omitempty"`
	ExecutedAt  time.Time `bun:"executed_at,notnull" json:"executed_at"`
	CreatedAt   time.Time `bun:"created_at,notnull" json:"created_at"`
}

// FeedbackSignal is published back to analysis-agent to adjust thresholds.
type FeedbackSignal struct {
	ClusterID string  `json:"cluster_id"`
	Metric    string  `json:"metric"`
	Signal    string  `json:"signal"`    // reinforcement | correction
	Magnitude float64 `json:"magnitude"` // 1.0 = normal
}

// ActionOutcome mirrors the action-agent publish payload.
type ActionOutcome struct {
	RequestID  string    `json:"request_id"`
	ClusterID  string    `json:"cluster_id"`
	DecisionID string    `json:"decision_id"`
	ActionType string    `json:"action_type"`
	TargetKind string    `json:"target_kind"`
	TargetName string    `json:"target_name"`
	Namespace  string    `json:"namespace"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	ExecutedAt time.Time `json:"executed_at"`
}
