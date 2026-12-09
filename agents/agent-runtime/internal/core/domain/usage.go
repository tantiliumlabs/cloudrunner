package domain

import (
	"errors"
	"time"

	"github.com/uptrace/bun"
)

// UsageKind is what a model call was made for.
type UsageKind string

const (
	UsageRun  UsageKind = "run"
	UsageChat UsageKind = "chat"
	// UsageService is a call another platform service made and reported
	// (AgentType holds the service's name).
	UsageService UsageKind = "service"
)

// LLMUsage is one model call: its tokens and what it cost. Rows are the
// source of truth for run totals and per-tenant spend.
type LLMUsage struct {
	bun.BaseModel    `bun:"table:agents.llm_usage"`
	ID               int64     `bun:"id,pk,autoincrement" json:"id"`
	CreatedAt        time.Time `bun:"created_at" json:"created_at"`
	TenantID         string    `bun:"tenant_id" json:"tenant_id"`
	Kind             UsageKind `bun:"kind" json:"kind"`
	RunID            string    `bun:"run_id" json:"run_id,omitempty"`
	AgentType        string    `bun:"agent_type" json:"agent_type,omitempty"`
	Model            string    `bun:"model" json:"model"`
	InputTokens      int64     `bun:"input_tokens" json:"input_tokens"`
	OutputTokens     int64     `bun:"output_tokens" json:"output_tokens"`
	CacheReadTokens  int64     `bun:"cache_read_tokens" json:"cache_read_tokens"`
	CacheWriteTokens int64     `bun:"cache_write_tokens" json:"cache_write_tokens"`
	CostUSD          float64   `bun:"cost_usd" json:"cost_usd"`
	// Priced is false when the model had no price configured (CostUSD is 0).
	Priced bool `bun:"priced" json:"priced"`
}

// UsageTotal is usage summed over one group (a tenant, model, agent, kind or
// day).
type UsageTotal struct {
	Key              string  `bun:"key" json:"key"`
	Calls            int64   `bun:"calls" json:"calls"`
	InputTokens      int64   `bun:"input_tokens" json:"input_tokens"`
	OutputTokens     int64   `bun:"output_tokens" json:"output_tokens"`
	CacheReadTokens  int64   `bun:"cache_read_tokens" json:"cache_read_tokens"`
	CacheWriteTokens int64   `bun:"cache_write_tokens" json:"cache_write_tokens"`
	CostUSD          float64 `bun:"cost_usd" json:"cost_usd"`
	Unpriced         int64   `bun:"unpriced" json:"unpriced_calls"`
}

// ErrBudgetExceeded stops a model call when its tenant has spent its monthly
// AI budget. It is a UserError so chat and run summaries show it as is.
var ErrBudgetExceeded error = &UserError{Msg: "This account has reached its monthly AI spending limit. Contact your platform admin to raise it."}

// ErrRunInterrupted marks a run that stopped because agent-runtime shut down;
// it is retried on another replica.
var ErrRunInterrupted = errors.New("run interrupted by shutdown")

// ErrRunAlreadyActive means an automatic run for the same agent and cluster is
// already pending or running.
var ErrRunAlreadyActive = errors.New("an automatic run for this agent and cluster is already in progress")

// ErrRunNotRetryable marks a run failure that another attempt would only
// repeat (a refusal, a missing key, an exhausted budget, a bad agent type).
var ErrRunNotRetryable = errors.New("run failed permanently")

// ErrTemporary marks a failure of a dependency that may recover (auth-service
// unreachable while resolving credentials); the run is retried.
var ErrTemporary = errors.New("temporary failure")
