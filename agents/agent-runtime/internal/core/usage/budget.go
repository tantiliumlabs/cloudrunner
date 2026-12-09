package usage

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// Budget caps monthly model spend (Router.Budget). A cap of 0 means no cap.
type Budget struct {
	repo ports.UsageRepository
	// PerTenant caps each tenant; Platform caps calls with no tenant
	// (platform staff runs and automatic runs).
	PerTenant float64
	Platform  float64
	// Limit, when set, replaces PerTenant and Platform: it returns the cap
	// for a tenant ("" is the platform), e.g. Limits.USD.
	Limit func(ctx context.Context, tenant string) float64
	// CacheFor is how long a month-to-date total is reused, so a run of many
	// calls does not query on every one. Spend can overshoot by what is spent
	// within this window.
	CacheFor time.Duration
	now      func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	spent float64
	at    time.Time
}

func NewBudget(repo ports.UsageRepository, perTenant, platform float64) *Budget {
	return &Budget{repo: repo, PerTenant: perTenant, Platform: platform, CacheFor: 30 * time.Second, now: time.Now, cache: map[string]cached{}}
}

// MonthStart is the first instant of t's month in UTC.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Check refuses a call once the tenant has spent its cap this month.
func (b *Budget) Check(ctx context.Context, req *llm.Request) error {
	limit := b.PerTenant
	if req.Tenant == "" {
		limit = b.Platform
	}
	if b.Limit != nil {
		limit = b.Limit(ctx, req.Tenant)
	}
	if limit <= 0 {
		return nil
	}
	spent, err := b.spent(ctx, req.Tenant)
	if err != nil {
		// Fail open: a metering outage must not take the agents down. Spend
		// is still recorded and the cap applies again once reads work.
		return nil
	}
	if spent >= limit {
		return fmt.Errorf("%w (spent $%.2f of $%.2f)", domain.ErrBudgetExceeded, spent, limit)
	}
	return nil
}

func (b *Budget) spent(ctx context.Context, tenant string) (float64, error) {
	now := b.now()
	b.mu.Lock()
	c, ok := b.cache[tenant]
	b.mu.Unlock()
	if ok && now.Sub(c.at) < b.CacheFor && MonthStart(c.at).Equal(MonthStart(now)) {
		return c.spent, nil
	}
	spent, err := b.repo.SpendSince(ctx, tenant, MonthStart(now))
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	b.cache[tenant] = cached{spent: spent, at: now}
	b.mu.Unlock()
	return spent, nil
}
