package usage

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCost(t *testing.T) {
	p, err := ParsePrices(`{"openai/gpt-x": {"input": 1, "output": 8}}`)
	if err != nil {
		t.Fatal(err)
	}
	// Sonnet 5.5: $2 in, $10 out, $0.10 cache read, $2.50 cache write per MTok.
	c, ok := p.Cost("anthropic/claude-sonnet-5-5", llm.Usage{InputTokens: 1_000_000, OutputTokens: 100_000, CacheReadTokens: 2_000_000, CacheWriteTokens: 400_000})
	if !ok || !near(c, 2+1+0.2+1) {
		t.Fatalf("sonnet cost %v %v", c, ok)
	}
	// Haiku 5.5 switches to long-context prices above 100K prompt tokens.
	short, _ := p.Cost("anthropic/claude-haiku-5-5", llm.Usage{InputTokens: 100_000, OutputTokens: 1_000_000})
	long, _ := p.Cost("anthropic/claude-haiku-5-5", llm.Usage{InputTokens: 100_001, OutputTokens: 1_000_000})
	if !near(short, 0.01+0.5) || !near(long, 0.100001*0.5+2.5) {
		t.Fatalf("haiku short %v long %v", short, long)
	}
	if c, ok := p.Cost("local/qwen3-32b", llm.Usage{InputTokens: 1e6}); !ok || c != 0 {
		t.Fatalf("local %v %v", c, ok)
	}
	if c, ok := p.Cost("openai/gpt-x", llm.Usage{OutputTokens: 1e6}); !ok || !near(c, 8) {
		t.Fatalf("override %v %v", c, ok)
	}
	if _, ok := p.Cost("openai/unknown", llm.Usage{InputTokens: 1}); ok {
		t.Fatal("unknown model priced")
	}
	if _, err := ParsePrices(`{"gpt-x": {}}`); err == nil {
		t.Fatal("reference without provider accepted")
	}
}

type memUsage struct {
	mu    sync.Mutex
	rows  []*domain.LLMUsage
	reads int
	err   error
}

func (m *memUsage) RecordUsage(_ context.Context, u *domain.LLMUsage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, u)
	return nil
}
func (m *memUsage) SpendSince(_ context.Context, tenant string, since time.Time) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	var s float64
	for _, r := range m.rows {
		if r.TenantID == tenant && !r.CreatedAt.Before(since) {
			s += r.CostUSD
		}
	}
	return s, m.err
}
func (m *memUsage) Totals(context.Context, ports.UsageQuery) ([]domain.UsageTotal, error) {
	return nil, nil
}
func (m *memUsage) RunTotals(context.Context, string) (domain.UsageTotal, string, error) {
	return domain.UsageTotal{}, "", nil
}

type quotaCalls struct {
	mu    sync.Mutex
	calls []string
	done  chan struct{}
}

func (q *quotaCalls) RecordUsage(_ context.Context, tenant, provider string, in, out int64) error {
	q.mu.Lock()
	q.calls = append(q.calls, tenant+"/"+provider)
	q.mu.Unlock()
	q.done <- struct{}{}
	return nil
}

func TestMeterAttributesAndReportsHostKeyUsage(t *testing.T) {
	repo := &memUsage{}
	quota := &quotaCalls{done: make(chan struct{}, 4)}
	m := NewMeter(repo, DefaultPrices, quota)

	ctx := With(context.Background(), Attribution{Kind: domain.UsageRun, TenantID: "t1", RunID: "r1", AgentType: "sre_orchestrator"})
	From(ctx).HostKey = true // set after credentials resolve
	m.Record(ctx, &llm.Request{}, "anthropic/claude-opus-5-5", llm.Usage{InputTokens: 1_000_000})
	select {
	case <-quota.done:
	case <-time.After(2 * time.Second):
		t.Fatal("host-key usage not reported")
	}
	r := repo.rows[0]
	if r.RunID != "r1" || r.TenantID != "t1" || r.Kind != domain.UsageRun || !near(r.CostUSD, 4) || !r.Priced {
		t.Fatalf("row %+v", r)
	}

	// The tenant's own key: metered, but nothing to report to the quota.
	own := With(context.Background(), Attribution{Kind: domain.UsageChat, TenantID: "t2"})
	m.Record(own, &llm.Request{}, "anthropic/claude-sonnet-5-5", llm.Usage{OutputTokens: 10})
	// No attribution: billed to the request's tenant as a run.
	m.Record(context.Background(), &llm.Request{Tenant: "t3"}, "openai/unknown", llm.Usage{InputTokens: 5})
	// Empty usage is not stored.
	m.Record(context.Background(), &llm.Request{}, "anthropic/claude-sonnet-5-5", llm.Usage{})

	if len(repo.rows) != 3 || repo.rows[1].Kind != domain.UsageChat || repo.rows[2].TenantID != "t3" || repo.rows[2].Priced {
		t.Fatalf("rows %+v %+v", repo.rows[1], repo.rows[2])
	}
	select {
	case <-quota.done:
		t.Fatal("non-host-key usage reported to the quota")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestBudget(t *testing.T) {
	repo := &memUsage{}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	repo.rows = []*domain.LLMUsage{
		{TenantID: "t1", CostUSD: 9, CreatedAt: now.Add(-time.Hour)},
		{TenantID: "t1", CostUSD: 50, CreatedAt: time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC)}, // last month
	}
	b := NewBudget(repo, 10, 0)
	b.now = func() time.Time { return now }
	if err := b.Check(context.Background(), &llm.Request{Tenant: "t1"}); err != nil {
		t.Fatalf("under cap: %v", err)
	}
	repo.rows = append(repo.rows, &domain.LLMUsage{TenantID: "t1", CostUSD: 2, CreatedAt: now})
	// Cached for CacheFor: the new spend is not seen yet.
	if err := b.Check(context.Background(), &llm.Request{Tenant: "t1"}); err != nil || repo.reads != 1 {
		t.Fatalf("cache: %v reads %d", err, repo.reads)
	}
	now = now.Add(31 * time.Second)
	err := b.Check(context.Background(), &llm.Request{Tenant: "t1"})
	var ue *domain.UserError
	if !errors.Is(err, domain.ErrBudgetExceeded) || !errors.As(err, &ue) {
		t.Fatalf("over cap: %v", err)
	}
	// Platform calls have no cap here; a read failure fails open.
	if err := b.Check(context.Background(), &llm.Request{}); err != nil {
		t.Fatal(err)
	}
	repo.err = errors.New("db down")
	now = now.Add(time.Minute)
	if err := b.Check(context.Background(), &llm.Request{Tenant: "t9"}); err != nil {
		t.Fatalf("fail open: %v", err)
	}
}
