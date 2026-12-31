// Package ports declares what the gateway's application layer needs from the
// outside world.
package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

// UsageStore keeps metered calls.
type UsageStore interface {
	RecordUsage(ctx context.Context, u *domain.Usage) error
	// SpendSince sums the cost of a tenant's calls ("" is the platform) since t.
	SpendSince(ctx context.Context, tenant string, t time.Time) (float64, error)
	// RunUsage sums a run's metered tokens (all kinds) and cost.
	RunUsage(ctx context.Context, runID string) (tokens int64, usd float64, err error)
}

// LimitStore reads the monthly caps platform staff set in Symphony.
type LimitStore interface {
	ListSpendLimits(ctx context.Context) ([]domain.SpendLimit, error)
}

// CaptureStore keeps captured prompts and completions.
type CaptureStore interface {
	SaveCapture(ctx context.Context, c *domain.Capture) error
	// PurgeCaptures deletes captures older than t and returns how many.
	PurgeCaptures(ctx context.Context, t time.Time) (int64, error)
}

// Resolved is the Anthropic key auth-service chose for a tenant.
type Resolved struct {
	APIKey        string
	Source        string // "tenant" or "host"
	NotConfigured bool
	QuotaExceeded bool
}

// Credentials resolves tenants' Anthropic keys and keeps their quota on the
// shared platform key (auth-service).
type Credentials interface {
	Configured() bool
	Resolve(ctx context.Context, tenant string) (*Resolved, error)
	RecordUsage(ctx context.Context, tenant, provider string, inputTokens, outputTokens int64) error
}

// RateLimiter is a token bucket per scope and alias. Take reserves an
// estimate before a call; Settle corrects the bucket by actual minus
// estimate after it (negative gives tokens back).
type RateLimiter interface {
	// Take returns ok, or how long to wait before the estimate fits.
	Take(ctx context.Context, key string, perMinute, tokens int64) (ok bool, retryAfter time.Duration, err error)
	Settle(ctx context.Context, key string, perMinute, delta int64) error
}

// Authenticator turns a caller's bearer token into its workload identity
// (namespace/serviceaccount).
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (string, error)
}

// Observer receives the gateway's events for metrics and alerts.
type Observer interface {
	// CallDone fires once per model attempt that ran, with its usage row and
	// the time to the first byte sent to the caller (0 if none was).
	CallDone(u *domain.Usage, ttft time.Duration)
	// BudgetRefused fires when a tenant over its cap is refused (decision L1).
	BudgetRefused(tenant string)
	// PlatformOverBudget fires when a platform call goes ahead over the
	// platform cap (platform calls are never refused).
	PlatformOverBudget()
	RateLimited(scope, alias string)
	Fallback(from, to string)
	BreakerOpen(provider string, open bool)
	// LimiterUnavailable fires when the rate-limit store fails and a call is
	// let through unlimited.
	LimiterUnavailable()
}

// NopObserver ignores every event.
type NopObserver struct{}

func (NopObserver) CallDone(*domain.Usage, time.Duration) {}
func (NopObserver) BudgetRefused(string)       {}
func (NopObserver) PlatformOverBudget()        {}
func (NopObserver) RateLimited(string, string) {}
func (NopObserver) Fallback(string, string)    {}
func (NopObserver) BreakerOpen(string, bool)   {}
func (NopObserver) LimiterUnavailable()        {}
