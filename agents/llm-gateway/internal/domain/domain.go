// Package domain holds the gateway's entities: who a model call is for, what
// it cost, and the errors a caller can be shown.
package domain

import (
	"errors"
	"time"
)

// Operation is what a call asks a model to do.
type Operation string

const (
	OpChat       Operation = "chat"
	OpEmbeddings Operation = "embeddings"
	OpRerank     Operation = "rerank"
)

// UsageKind is what a call was made for. The values match the ones
// agent-runtime has always written, so AI Spend keeps grouping by them.
type UsageKind string

const (
	UsageRun     UsageKind = "run"     // an agent run
	UsageChat    UsageKind = "chat"    // a chat turn
	UsageService UsageKind = "service" // a service calling a model directly
	UsageEval    UsageKind = "eval"    // an evaluation run
)

// ParseUsageKind maps a header value to a kind; anything unknown is a service
// call, or a run when the call names one.
func ParseUsageKind(s, runID string) UsageKind {
	switch k := UsageKind(s); k {
	case UsageRun, UsageChat, UsageService, UsageEval:
		return k
	}
	if runID != "" {
		return UsageRun
	}
	return UsageService
}

// Call is one request to the gateway: who sent it, who it is for, and which
// alias or model it asks for.
type Call struct {
	Caller string // namespace/serviceaccount of the calling workload
	Tenant string // empty for platform work
	Agent  string // agent ID from its agent.yaml, if an agent made the call
	Run    string // run ID, if the call belongs to a run
	// RunMaxUSD and RunMaxTokens are the run's limits, from the caller;
	// 0 means none.
	RunMaxUSD    float64
	RunMaxTokens int64
	Kind         UsageKind
	Op           Operation
	Model        string // what the caller asked for: an alias or a provider/model reference
}

// Scope names whose budget and rate limits a call counts against.
func (c Call) Scope() string {
	if c.Tenant == "" {
		return ScopePlatform
	}
	return c.Tenant
}

// Spend-limit scopes, as agent-runtime's spend_limits table stores them.
const (
	ScopePlatform      = "platform"
	ScopeTenantDefault = "tenant_default"
)

// KeySource says whose provider key served a call.
type KeySource string

const (
	KeyTenant   KeySource = "tenant"   // the tenant's own key
	KeyHost     KeySource = "host"     // the platform key, shared within the tenant's quota
	KeyPlatform KeySource = "platform" // the gateway's own configured key
)

// Usage is one metered model call (one row of llm_gateway.usage).
type Usage struct {
	CreatedAt        time.Time
	TenantID         string
	Kind             UsageKind
	RunID            string
	AgentID          string
	Model            string // provider/model that served the call
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          float64
	Priced           bool
	Caller           string
	Alias            string
	Operation        Operation
	KeySource        KeySource
	Status           string // "ok" or "error"
	LatencyMS        int64
}

// SpendLimit is a monthly cap for one scope; 0 means no cap.
type SpendLimit struct {
	Scope      string
	MonthlyUSD float64
}

// Capture is a recorded prompt and completion, kept only when capture is on
// for the call's agent, redacted, and deleted after the retention period.
type Capture struct {
	CreatedAt  time.Time
	TenantID   string
	AgentID    string
	RunID      string
	Model      string
	Request    string
	Completion string
}

// UserError is an error whose message is safe and useful to show the caller.
type UserError struct {
	Status int // HTTP status
	Type   string
	Msg    string
	// RetryAfter, when set, is how long the caller should wait (seconds).
	RetryAfter int
	Err        error
}

func (e *UserError) Error() string { return e.Msg }
func (e *UserError) Unwrap() error { return e.Err }

var (
	// ErrBudgetExceeded: the tenant has spent its monthly AI cap.
	ErrBudgetExceeded = errors.New("monthly AI spending limit reached")
	// ErrRunLimit: the run has used the tokens or spend its agent allows.
	ErrRunLimit = errors.New("run limit reached")
	// ErrBudgetUnavailable: the spend could not be read and the tenant has a cap.
	ErrBudgetUnavailable = errors.New("AI spend could not be checked")
	// ErrRateLimited: the tenant's token bucket for this alias is empty.
	ErrRateLimited = errors.New("token rate limit reached")
	// ErrNoKey: no provider key is configured for the tenant.
	ErrNoKey = errors.New("no provider key configured")
	// ErrQuotaExceeded: the tenant's quota on the shared platform key is used up.
	ErrQuotaExceeded = errors.New("AI usage quota exceeded")
	// ErrUnknownModel: the request names no alias or allowed model.
	ErrUnknownModel = errors.New("unknown model")
	// ErrUnavailable: every model for the request is failing or switched off.
	ErrUnavailable = errors.New("no model is available for this request")
)
