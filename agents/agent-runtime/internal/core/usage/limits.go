package usage

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

// Where a cap came from.
const (
	SourceTenant  = "tenant"  // the tenant's own setting
	SourceSetting = "setting" // the platform or default-tenant setting
	SourceEnv     = "env"     // AGENT_*_MONTHLY_BUDGET_USD
)

// Limit is the monthly cap in force for one tenant (or the platform).
// USD 0 means no cap.
type Limit struct {
	USD    float64 `json:"monthly_usd"`
	Source string  `json:"source"`
}

// Limits resolves monthly caps: a tenant's own setting, else the default
// tenant setting, else the env value (the platform: its setting, else env).
// Settings are read from the store at most every CacheFor; a store outage
// keeps the last settings read (or the env values if none were).
type Limits struct {
	repo        ports.SpendLimitRepository
	EnvTenant   float64
	EnvPlatform float64
	CacheFor    time.Duration
	now         func() time.Time

	mu     sync.Mutex
	rows   map[string]float64
	loaded time.Time
}

// NewLimits builds a resolver; repo may be nil (env values only).
func NewLimits(repo ports.SpendLimitRepository, envTenant, envPlatform float64) *Limits {
	return &Limits{repo: repo, EnvTenant: envTenant, EnvPlatform: envPlatform, CacheFor: 30 * time.Second, now: time.Now}
}

// For is the cap for a tenant ("" is the platform).
func (l *Limits) For(ctx context.Context, tenant string) Limit {
	rows := l.settings(ctx)
	if tenant == "" {
		if v, ok := rows[domain.ScopePlatform]; ok {
			return Limit{USD: v, Source: SourceSetting}
		}
		return Limit{USD: l.EnvPlatform, Source: SourceEnv}
	}
	if v, ok := rows[tenant]; ok {
		return Limit{USD: v, Source: SourceTenant}
	}
	if v, ok := rows[domain.ScopeTenantDefault]; ok {
		return Limit{USD: v, Source: SourceSetting}
	}
	return Limit{USD: l.EnvTenant, Source: SourceEnv}
}

// USD is For without the source, for Budget.Limit.
func (l *Limits) USD(ctx context.Context, tenant string) float64 { return l.For(ctx, tenant).USD }

// Invalidate makes the next lookup read the store (after a change).
func (l *Limits) Invalidate() {
	l.mu.Lock()
	l.loaded = time.Time{}
	l.mu.Unlock()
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
