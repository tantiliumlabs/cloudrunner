package application

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// Limits resolves monthly caps: a tenant's own setting, else the default
// tenant setting, else EnvTenant (the platform: its setting, else
// EnvPlatform). Settings are read at most every CacheFor; a store outage
// keeps the last settings read, or the env values if none were.
type Limits struct {
	repo        ports.LimitStore
	EnvTenant   float64
	EnvPlatform float64
	CacheFor    time.Duration
	now         func() time.Time

	mu     sync.Mutex
	rows   map[string]float64
	loaded time.Time
}

// NewLimits builds a resolver; repo may be nil (env values only).
func NewLimits(repo ports.LimitStore, envTenant, envPlatform float64) *Limits {
	return &Limits{repo: repo, EnvTenant: envTenant, EnvPlatform: envPlatform, CacheFor: 30 * time.Second, now: time.Now}
}

// USD is the monthly cap for a scope (a tenant ID or domain.ScopePlatform).
func (l *Limits) USD(ctx context.Context, scope string) float64 {
	rows := l.settings(ctx)
	if scope == domain.ScopePlatform {
		if v, ok := rows[domain.ScopePlatform]; ok {
			return v
		}
		return l.EnvPlatform
	}
	if v, ok := rows[scope]; ok {
		return v
	}
	if v, ok := rows[domain.ScopeTenantDefault]; ok {
		return v
	}
	return l.EnvTenant
}

func (l *Limits) settings(ctx context.Context) map[string]float64 {
	if l.repo == nil {
		return nil
	}
	now := l.now()
	l.mu.Lock()
	if !l.loaded.IsZero() && now.Sub(l.loaded) < l.CacheFor {
		rows := l.rows
		l.mu.Unlock()
		return rows
	}
	l.mu.Unlock()
	list, err := l.repo.ListSpendLimits(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		slog.Warn("spend limits: read failed, keeping the last values", "err", err)
		return l.rows
	}
	rows := make(map[string]float64, len(list))
	for _, r := range list {
		rows[r.Scope] = r.MonthlyUSD
	}
	l.rows, l.loaded = rows, now
	return rows
}

// Budget checks month-to-date spend against the cap before each call.
//
// Decision L1 (22 Dec 2026): a tenant over its cap is refused, and staff are
// alerted. Platform work (no tenant) is never refused: it goes ahead and
// raises the alert instead. When spend cannot be read, the last value read
// is used; with none, a tenant that has a cap is refused, because a cap
// that fails open is not a cap.
type Budget struct {
	repo   ports.UsageStore
	limits *Limits
	obs    ports.Observer
	// CacheFor is how long a month-to-date total is reused. Spend can
	// overshoot a cap by what is spent within this window.
	CacheFor time.Duration
	now      func() time.Time

	mu    sync.Mutex
	cache map[string]spent
}

type spent struct {
	usd float64
	at  time.Time
}

func NewBudget(repo ports.UsageStore, limits *Limits, obs ports.Observer) *Budget {
	if obs == nil {
		obs = ports.NopObserver{}
	}
	return &Budget{repo: repo, limits: limits, obs: obs, CacheFor: 15 * time.Second, now: time.Now, cache: map[string]spent{}}
}

// MonthStart is the first instant of t's month in UTC.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Check returns nil when the call may go ahead.
func (b *Budget) Check(ctx context.Context, call domain.Call) error {
	scope := call.Scope()
	limit := b.limits.USD(ctx, scope)
	if limit <= 0 {
		return nil
	}
	usd, err := b.spent(ctx, call.Tenant)
	if err != nil {
		if call.Tenant == "" {
			slog.Warn("AI spend unreadable; allowing platform call", "err", err)
			return nil
		}
		slog.Error("AI spend unreadable; refusing tenant call", "tenant", call.Tenant, "err", err)
		return &domain.UserError{Status: http.StatusServiceUnavailable, Type: "overloaded_error",
			Msg: "AI spend could not be checked. Try again shortly.", RetryAfter: 15, Err: domain.ErrBudgetUnavailable}
	}
	if usd < limit {
		return nil
	}
	if call.Tenant == "" {
		b.obs.PlatformOverBudget()
		slog.Warn("platform over its monthly AI cap; allowing", "spent", usd, "limit", limit)
		return nil
	}
	b.obs.BudgetRefused(call.Tenant)
	slog.Warn("tenant over its monthly AI cap; refused", "tenant", call.Tenant, "spent", usd, "limit", limit)
	return &domain.UserError{Status: http.StatusPaymentRequired, Type: "budget_exceeded",
		Msg: fmt.Sprintf("Monthly AI spending limit reached ($%.2f of $%.2f). Ask your platform admin to raise it.", usd, limit),
		Err: domain.ErrBudgetExceeded}
}

// spent returns month-to-date spend, reusing a recent read, and on a read
// failure the last value read this month.
func (b *Budget) spent(ctx context.Context, tenant string) (float64, error) {
	now := b.now()
	b.mu.Lock()
	c, ok := b.cache[tenant]
	b.mu.Unlock()
	sameMonth := ok && MonthStart(c.at).Equal(MonthStart(now))
	if sameMonth && now.Sub(c.at) < b.CacheFor {
		return c.usd, nil
	}
	usd, err := b.repo.SpendSince(ctx, tenant, MonthStart(now))
	if err != nil {
		if sameMonth {
			return c.usd, nil
		}
		return 0, err
	}
	b.mu.Lock()
	b.cache[tenant] = spent{usd: usd, at: now}
	b.mu.Unlock()
	return usd, nil
}

// Add counts a call's cost into the cached total at once, so a burst of
// calls inside CacheFor cannot overshoot by more than the calls in flight.
func (b *Budget) Add(tenant string, usd float64) {
	if usd <= 0 {
		return
	}
	b.mu.Lock()
	if c, ok := b.cache[tenant]; ok {
		c.usd += usd
		b.cache[tenant] = c
	}
	b.mu.Unlock()
}
