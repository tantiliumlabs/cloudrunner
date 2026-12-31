package usage

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// Attribution says who a model call is billed to and why it was made.
type Attribution struct {
	Kind      domain.UsageKind
	TenantID  string
	RunID     string
	AgentType string
	// HostKey is true when the call uses the platform's shared Anthropic key,
	// whose per-tenant quota auth-service keeps.
	HostKey bool
	// RunMaxCostUSD and RunMaxTokens are the run's limits, which the
	// gateway enforces too; 0 means none.
	RunMaxCostUSD float64
	RunMaxTokens  int64
}

type attributionKey struct{}

// With attaches an attribution to ctx; model calls made with ctx are metered
// against it.
func With(ctx context.Context, a Attribution) context.Context {
	return context.WithValue(ctx, attributionKey{}, &a)
}

// From returns the attribution on ctx, if any. It is a pointer so a caller can
// fill in HostKey after resolving credentials.
func From(ctx context.Context) *Attribution {
	a, _ := ctx.Value(attributionKey{}).(*Attribution)
	return a
}
