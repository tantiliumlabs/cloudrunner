package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

type RunRepository interface {
	CreateRun(ctx context.Context, run *domain.AgentRun) error
	UpdateRun(ctx context.Context, run *domain.AgentRun) error
	GetRun(ctx context.Context, id string) (*domain.AgentRun, error)
	ListRuns(ctx context.Context, filter RunFilter) ([]*domain.AgentRun, error)
	SaveToolCall(ctx context.Context, tc *domain.AgentToolCall) error
	ListToolCalls(ctx context.Context, runID string) ([]*domain.AgentToolCall, error)
	SaveMessages(ctx context.Context, msgs []*domain.AgentMessage) error
	ListMessages(ctx context.Context, runID string) ([]*domain.AgentMessage, error)
	// FailStaleRuns fails runs still pending or running that started before
	// startedBefore, returning how many it changed.
	FailStaleRuns(ctx context.Context, startedBefore time.Time, summary string) (int, error)
}

type RunFilter struct {
	AgentType domain.AgentType
	Status    domain.RunStatus
	ClusterID string
	// TenantID restricts to runs owned by this tenant -- set for a
	// customer caller, left empty for super_admin's unrestricted listing.
	TenantID string
	// Trigger is "auto" or "manual"; empty lists both.
	Trigger string
	// Limit is the page size (default 50, at most 200); Offset skips rows.
	Limit  int
	Offset int
}

type AgentRunner interface {
	Execute(ctx context.Context, run *domain.AgentRun, sseSink chan<- domain.SSEEvent) error
}

// Chatter answers a chat conversation, streaming events to emit, and returns
// the tokens it used (also on failure).
type Chatter interface {
	Chat(ctx context.Context, caller domain.ChatCaller, history []domain.ChatMessage, emit func(domain.ChatEvent)) (int64, error)
}

// ApprovalFilter narrows a listing. TenantID restricts to one tenant's
// approvals (customer callers); empty lists all.
type ApprovalFilter struct {
	Status   domain.ApprovalStatus
	TenantID string
	RunID    string
	Limit    int
}

// ApprovalRepository stores proposed changes.
type ApprovalRepository interface {
	CreateApproval(ctx context.Context, a *domain.Approval) error
	GetApproval(ctx context.Context, id string) (*domain.Approval, error)
	ListApprovals(ctx context.Context, f ApprovalFilter) ([]*domain.Approval, error)
	// TransitionApproval moves an approval from one status to another only
	// if it is still in `from`, recording who decided and any result. It
	// returns domain.ErrApprovalNotPending when the approval has moved on, so
	// two approvers can never both execute it.
	TransitionApproval(ctx context.Context, id string, from, to domain.ApprovalStatus, decidedBy, note, result string) error
}

// CheckpointStore keeps each unfinished run's conversation (llm.EncodeMessages)
// as of its last completed step, so a later attempt resumes from there.
type CheckpointStore interface {
	SaveCheckpoint(ctx context.Context, runID string, iterations int, messages []byte) error
	// LoadCheckpoint returns nil messages when the run has none.
	LoadCheckpoint(ctx context.Context, runID string) (messages []byte, iterations int, err error)
	DeleteCheckpoint(ctx context.Context, runID string) error
	// PruneCheckpoints deletes the checkpoints of runs that have finished
	// (a reaped run, say), returning how many.
	PruneCheckpoints(ctx context.Context) (int, error)
}

// CallLedger records change tool calls by idempotency key (run ID and the
// model's call ID).
type CallLedger interface {
	// BeginCall records a call as started. If the key exists already it
	// returns the existing record and false, and records nothing.
	BeginCall(ctx context.Context, c domain.ToolCallKey) (*domain.ToolCallKey, bool, error)
	FinishCall(ctx context.Context, runID, callID, output string, isError bool) error
}

// Approvals is the approval workflow the HTTP layer drives.
type Approvals interface {
	ListApprovals(ctx context.Context, who domain.Approver, f ApprovalFilter) ([]*domain.Approval, error)
	GetApproval(ctx context.Context, who domain.Approver, id string) (*domain.Approval, error)
	Approve(ctx context.Context, who domain.Approver, id, reviewedHash, note string) (*domain.Approval, error)
	Reject(ctx context.Context, who domain.Approver, id, note string) (*domain.Approval, error)
}

// UsageQuery selects metered model calls for a report.
type UsageQuery struct {
	TenantID   string // empty: every tenant (platform staff only)
	AllTenants bool   // true with an empty TenantID lists every tenant; false limits to platform calls
	From, To   time.Time
	// GroupBy is one of tenant, model, agent, kind or day.
	GroupBy string
}

// UsageRepository stores metered model calls.
type UsageRepository interface {
	RecordUsage(ctx context.Context, u *domain.LLMUsage) error
	// SpendSince is a tenant's spend in US dollars since a time ("" is
	// platform calls with no tenant).
	SpendSince(ctx context.Context, tenantID string, since time.Time) (float64, error)
	Totals(ctx context.Context, q UsageQuery) ([]domain.UsageTotal, error)
	// RunTotals sums a run's calls and names the model of its latest call.
	RunTotals(ctx context.Context, runID string) (domain.UsageTotal, string, error)
}

// SpendLimitRepository stores the monthly spend caps staff set.
type SpendLimitRepository interface {
	ListSpendLimits(ctx context.Context) ([]domain.SpendLimit, error)
	// PutSpendLimit creates or replaces the cap for l.Scope.
	PutSpendLimit(ctx context.Context, l *domain.SpendLimit) error
	// DeleteSpendLimit removes a cap, so the scope falls back to its default.
	DeleteSpendLimit(ctx context.Context, scope string) error
}

// NamespaceOwners says which tenant owns a host-cluster namespace: "" for
// the platform, domain.ErrOwnerUnknown for a vCluster with no known tenant.
type NamespaceOwners interface {
	TenantFor(ctx context.Context, namespace string) (string, error)
}

// RunQueue makes runs durable: Enqueue stores a new run and queues its
// execution in one transaction, so a run is never stored without being
// executed, nor executed without being stored.
type RunQueue interface {
	Enqueue(ctx context.Context, run *domain.AgentRun) error
}
