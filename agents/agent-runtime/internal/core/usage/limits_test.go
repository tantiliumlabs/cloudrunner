package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

type memLimits struct {
	rows  []domain.SpendLimit
	err   error
	reads int
}

func (m *memLimits) ListSpendLimits(context.Context) ([]domain.SpendLimit, error) {
	m.reads++
	return m.rows, m.err
}
func (m *memLimits) PutSpendLimit(context.Context, *domain.SpendLimit) error { return nil }
func (m *memLimits) DeleteSpendLimit(context.Context, string) error          { return nil }

func TestLimitsResolution(t *testing.T) {
	ctx := context.Background()
	repo := &memLimits{}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	l := NewLimits(repo, 25, 200)
	l.now = func() time.Time { return now }

	// No settings: env values.
	if got := l.For(ctx, "t1"); got != (Limit{USD: 25, Source: SourceEnv}) {
		t.Fatalf("env tenant: %+v", got)
	}
	if got := l.For(ctx, ""); got != (Limit{USD: 200, Source: SourceEnv}) {
		t.Fatalf("env platform: %+v", got)
	}

	// Settings apply after the cache window or an Invalidate.
	repo.rows = []domain.SpendLimit{
		{Scope: domain.ScopePlatform, MonthlyUSD: 500},
		{Scope: domain.ScopeTenantDefault, MonthlyUSD: 40},
		{Scope: "t2", MonthlyUSD: 0},
	}
	if got := l.For(ctx, "t1"); got.USD != 25 || repo.reads != 1 {
		t.Fatalf("cached: %+v reads %d", got, repo.reads)
	}
	l.Invalidate()
	if got := l.For(ctx, "t1"); got != (Limit{USD: 40, Source: SourceSetting}) {
		t.Fatalf("default setting: %+v", got)
	}
	if got := l.For(ctx, "t2"); got != (Limit{USD: 0, Source: SourceTenant}) {
		t.Fatalf("tenant override of 0 (no cap): %+v", got)
	}
	if got := l.For(ctx, ""); got != (Limit{USD: 500, Source: SourceSetting}) {
		t.Fatalf("platform setting: %+v", got)
	}

	// A store outage keeps the last settings.
	repo.err = errors.New("db down")
	now = now.Add(time.Minute)
	if got := l.For(ctx, "t1"); got.USD != 40 {
		t.Fatalf("outage: %+v", got)
	}
}

func TestBudgetUsesLimits(t *testing.T) {
	ctx := context.Background()
	usage := &memUsage{rows: []*domain.LLMUsage{{TenantID: "t1", CostUSD: 30, CreatedAt: time.Now()}}}
	limits := NewLimits(&memLimits{rows: []domain.SpendLimit{{Scope: "t1", MonthlyUSD: 20}}}, 100, 0)
	b := NewBudget(usage, 100, 0)
	b.Limit = limits.USD
	if err := b.Check(ctx, &llm.Request{Tenant: "t1"}); !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("override should cap t1: %v", err)
	}
	if err := b.Check(ctx, &llm.Request{Tenant: "t3"}); err != nil {
		t.Fatalf("t3 falls back to env 100: %v", err)
	}
}
