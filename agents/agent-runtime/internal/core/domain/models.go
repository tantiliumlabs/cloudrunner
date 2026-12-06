package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type AgentType string

const (
	AgentTypeSRE             AgentType = "sre_orchestrator"
	AgentTypeSecurity        AgentType = "security_auditor"
	AgentTypeCost            AgentType = "cost_optimizer"
	AgentTypeIncident        AgentType = "incident_responder"
	AgentTypeNodeOps         AgentType = "node_ops"
	AgentTypeLoadTestAnalyst AgentType = "load_test_analyst"
	AgentTypeAppAdvisor      AgentType = "app_advisor"
)

type RunStatus string

const (
	RunStatusPending   RunStatus = "pending"
	RunStatusRunning   RunStatus = "running"
	RunStatusCompleted RunStatus = "completed"
	RunStatusFailed    RunStatus = "failed"
)

// Finished reports whether a run reached a final state.
func (s RunStatus) Finished() bool { return s == RunStatusCompleted || s == RunStatusFailed }

type AgentRun struct {
	bun.BaseModel `bun:"table:agents.runs"`
	ID            string    `bun:"id,pk" json:"id"`
	AgentType     AgentType `bun:"agent_type" json:"agent_type"`
	ClusterID     string    `bun:"cluster_id" json:"cluster_id"`
	// TenantID/TargetNamespace are empty for a super_admin-triggered run
	// (free-text ClusterID, unrestricted, unchanged behavior). For a
	// customer-triggered run, both are derived from auth rather than
	// client input: TenantID stamps ownership for ListRuns/GetRun
	// filtering, TargetNamespace is deterministically injected into every
	// tool call the LLM makes (see instrumented_tool.go) instead of
	// letting the LLM pick a target from prompt content.
	TenantID        string    `bun:"tenant_id" json:"tenant_id,omitempty"`
	TargetNamespace string    `bun:"target_namespace" json:"target_namespace,omitempty"`
	Trigger         string    `bun:"trigger" json:"trigger"`
	Prompt          string    `bun:"prompt" json:"prompt"`
	Status          RunStatus `bun:"status" json:"status"`
	Summary         string    `bun:"summary" json:"summary"`
	TokensUsed      int       `bun:"tokens_used" json:"tokens_used"`
	// Usage and cost across every model call of every attempt, summed from
	// agents.llm_usage when the run finishes.
	InputTokens      int64   `bun:"input_tokens" json:"input_tokens"`
	OutputTokens     int64   `bun:"output_tokens" json:"output_tokens"`
	CacheReadTokens  int64   `bun:"cache_read_tokens" json:"cache_read_tokens"`
	CacheWriteTokens int64   `bun:"cache_write_tokens" json:"cache_write_tokens"`
	CostUSD          float64 `bun:"cost_usd" json:"cost_usd"`
	// Model is the model that answered last ("provider/model").
	Model string `bun:"model" json:"model,omitempty"`
	// Attempts counts executions; a run is retried after a crash, a restart
	// or a transient model failure.
	Attempts   int        `bun:"attempts" json:"attempts"`
	StartedAt  time.Time  `bun:"started_at" json:"started_at"`
	FinishedAt *time.Time `bun:"finished_at,nullzero" json:"finished_at,omitempty"`
}

type AgentMessage struct {
	bun.BaseModel `bun:"table:agents.messages"`
	ID            string    `bun:"id,pk" json:"id"`
	RunID         string    `bun:"run_id" json:"run_id"`
	Role          string    `bun:"role" json:"role"`
	Content       string    `bun:"content" json:"content"`
	CreatedAt     time.Time `bun:"created_at" json:"created_at"`
}

type AgentToolCall struct {
	bun.BaseModel `bun:"table:agents.tool_calls"`
	ID            string    `bun:"id,pk" json:"id"`
	RunID         string    `bun:"run_id" json:"run_id"`
	ToolName      string    `bun:"tool_name" json:"tool_name"`
	Input         string    `bun:"input" json:"input"`
	Output        string    `bun:"output" json:"output"`
	DurationMs    int64     `bun:"duration_ms" json:"duration_ms"`
	CreatedAt     time.Time `bun:"created_at" json:"created_at"`
}

type SSEEvent struct {
	Type    string `json:"type"`
	RunID   string `json:"run_id"`
	Payload any    `json:"payload"`
}

type InsightMessage struct {
	ClusterID string    `json:"cluster_id"`
	RiskScore float64   `json:"risk_score"`
	Summary   string    `json:"summary"`
	Anomalies []Anomaly `json:"anomalies"`
}

type Anomaly struct {
	Metric   string  `json:"metric"`
	Value    float64 `json:"value"`
	Baseline float64 `json:"baseline"`
	ZScore   float64 `json:"z_score"`
	Severity string  `json:"severity"`
}
