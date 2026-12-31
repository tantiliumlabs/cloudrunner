package application

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestRoutes(t *testing.T) {
	r, err := RoutesFromEnv(env(map[string]string{
		"LLM_TIER_STANDARD":  "anthropic/claude-sonnet-5-5, local/qwen3-32b",
		"LLM_TIER_EMBED":     "local/bge-m3",
		"LLM_ALLOWED_MODELS": "openai/gpt-x",
	}))
	if err != nil {
		t.Fatal(err)
	}
	alias, refs, err := r.Resolve(domain.OpChat, "")
	if err != nil || alias != "standard" || strings.Join(refs, ",") != "anthropic/claude-sonnet-5-5,local/qwen3-32b" {
		t.Fatalf("default chat: %q %v %v", alias, refs, err)
	}
	if alias, refs, _ := r.Resolve(domain.OpChat, "deep"); alias != "deep" || refs[0] != "anthropic/claude-opus-5-5" {
		t.Fatalf("deep default: %q %v", alias, refs)
	}
	// A pinned model counts against the alias that lists it.
	if alias, refs, _ := r.Resolve(domain.OpChat, "local/qwen3-32b"); alias != "standard" || len(refs) != 1 {
		t.Fatalf("pinned: %q %v", alias, refs)
	}
	if alias, _, err := r.Resolve(domain.OpChat, "openai/gpt-x"); err != nil || alias != "openai/gpt-x" {
		t.Fatalf("allowed extra: %q %v", alias, err)
	}
	if alias, refs, _ := r.Resolve(domain.OpEmbeddings, ""); alias != "embed" || refs[0] != "local/bge-m3" {
		t.Fatalf("embed: %q %v", alias, refs)
	}
	for _, bad := range []struct {
		op    domain.Operation
		model string
	}{{domain.OpChat, "claude-unknown"}, {domain.OpChat, "embed"}, {domain.OpEmbeddings, "standard"}, {domain.OpEmbeddings, "anthropic/claude-sonnet-5-5"}} {
		var ue *domain.UserError
		if _, _, err := r.Resolve(bad.op, bad.model); !errors.As(err, &ue) || ue.Status != 400 {
			t.Fatalf("%s %q should be refused: %v", bad.op, bad.model, err)
		}
	}
	if _, err := RoutesFromEnv(env(map[string]string{"LLM_TIER_EMBED": "anthropic/x"})); err == nil {
		t.Fatal("anthropic embed accepted")
	}
	if _, err := RoutesFromEnv(env(map[string]string{"LLM_TIER_FAST": "acme/x"})); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

type memUsage struct {
	mu   sync.Mutex
	rows []*domain.Usage
	err  error
}

func (m *memUsage) RecordUsage(_ context.Context, u *domain.Usage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, u)
	return nil
}

func (m *memUsage) RunUsage(_ context.Context, runID string) (int64, float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, 0, m.err
	}
	var tokens int64
	var usd float64
	for _, r := range m.rows {
		if r.RunID == runID {
			tokens += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
			usd += r.CostUSD
		}
	}
	return tokens, usd, nil
}

func (m *memUsage) SpendSince(_ context.Context, tenant string, since time.Time) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, m.err
	}
	var s float64
	for _, r := range m.rows {
		if r.TenantID == tenant && !r.CreatedAt.Before(since) {
			s += r.CostUSD
		}
	}
	return s, nil
}

type memLimits []domain.SpendLimit

func (m memLimits) ListSpendLimits(context.Context) ([]domain.SpendLimit, error) { return m, nil }

type countObs struct {
	ports.NopObserver
	refused, overPlatform int
}

func (c *countObs) BudgetRefused(string) { c.refused++ }
func (c *countObs) PlatformOverBudget()  { c.overPlatform++ }

func TestBudgetDecisionL1(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	usage := &memUsage{rows: []*domain.Usage{
		{TenantID: "t1", CostUSD: 30, CreatedAt: now.Add(-time.Hour)},
		{TenantID: "", CostUSD: 600, CreatedAt: now.Add(-time.Hour)},
		{TenantID: "t2", CostUSD: 99, CreatedAt: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}, // last month
	}}
	obs := &countObs{}
	limits := NewLimits(memLimits{{Scope: domain.ScopePlatform, MonthlyUSD: 500}, {Scope: domain.ScopeTenantDefault, MonthlyUSD: 20}}, 100, 0)
	b := NewBudget(usage, limits, obs)
	b.now = func() time.Time { return now }

	// A tenant over its cap is refused with 402 and an alert.
	err := b.Check(ctx, domain.Call{Tenant: "t1"})
	var ue *domain.UserError
	if !errors.As(err, &ue) || ue.Status != 402 || !errors.Is(err, domain.ErrBudgetExceeded) || obs.refused != 1 {
		t.Fatalf("t1 over cap: %v (refused %d)", err, obs.refused)
	}
	// Last month's spend does not count.
	if err := b.Check(ctx, domain.Call{Tenant: "t2"}); err != nil {
		t.Fatalf("t2: %v", err)
	}
	// Platform work over its cap goes ahead, with an alert.
	if err := b.Check(ctx, domain.Call{}); err != nil || obs.overPlatform != 1 {
		t.Fatalf("platform: %v (alerts %d)", err, obs.overPlatform)
	}
	// Spend the store cannot read: the last value read is used...
	usage.err = errors.New("db down")
	now = now.Add(time.Minute)
	if err := b.Check(ctx, domain.Call{Tenant: "t2"}); err != nil {
		t.Fatalf("stale value for t2: %v", err)
	}
	// ...and with none, a capped tenant is refused (fail closed), while
	// platform work goes ahead.
	if err := b.Check(ctx, domain.Call{Tenant: "t3"}); !errors.As(err, &ue) || ue.Status != 503 {
		t.Fatalf("t3 unreadable: %v", err)
	}
	usage.err = nil
	b.cache = map[string]spent{}
	usage.err = errors.New("db down")
	if err := b.Check(ctx, domain.Call{}); err != nil {
		t.Fatalf("platform unreadable: %v", err)
	}
}

func TestBudgetAddCountsInFlightSpend(t *testing.T) {
	ctx := context.Background()
	usage := &memUsage{}
	b := NewBudget(usage, NewLimits(nil, 10, 0), nil)
	if err := b.Check(ctx, domain.Call{Tenant: "t1"}); err != nil {
		t.Fatal(err)
	}
	b.Add("t1", 11) // a call finished inside the cache window
	if err := b.Check(ctx, domain.Call{Tenant: "t1"}); !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("cached spend not updated: %v", err)
	}
}

func TestBreakers(t *testing.T) {
	now := time.Unix(0, 0)
	b := NewBreakers(3, 30*time.Second, nil)
	b.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		b.Failure("anthropic")
	}
	if !b.Allow("anthropic") {
		t.Fatal("open before threshold")
	}
	b.Failure("anthropic")
	if b.Allow("anthropic") {
		t.Fatal("closed after threshold")
	}
	if !b.Allow("local") {
		t.Fatal("breakers are per provider")
	}
	now = now.Add(31 * time.Second)
	if !b.Allow("anthropic") {
		t.Fatal("no probe after cooldown")
	}
	if b.Allow("anthropic") {
		t.Fatal("second call while probing")
	}
	b.Failure("anthropic") // the probe fails: open again
	if b.Allow("anthropic") {
		t.Fatal("closed after failed probe")
	}
	now = now.Add(31 * time.Second)
	if !b.Allow("anthropic") {
		t.Fatal("no second probe")
	}
	b.Success("anthropic")
	for i := 0; i < 2; i++ { // closed: no single-probe limit any more
		if !b.Allow("anthropic") {
			t.Fatal("not closed after a good probe")
		}
	}
}

func TestRates(t *testing.T) {
	r, err := ParseRates(`{"standard": 1000, "platform/*": 0}`)
	if err != nil {
		t.Fatal(err)
	}
	if r.For("t1", "standard") != 1000 || r.For("t1", "fast") != DefaultRates["*"] || r.For("t1", "deep") != DefaultRates["deep"] {
		t.Fatalf("tenant rates: %v", r)
	}
	if r.For(domain.ScopePlatform, "standard") != 0 {
		t.Fatal("platform override")
	}
	if _, err := ParseRates(`{"x": -1}`); err == nil {
		t.Fatal("negative accepted")
	}
}

type fakeLimiter struct {
	ok      bool
	err     error
	settled int64
}

func (f *fakeLimiter) Take(context.Context, string, int64, int64) (bool, time.Duration, error) {
	return f.ok, 2500 * time.Millisecond, f.err
}
func (f *fakeLimiter) Settle(_ context.Context, _ string, _ int64, d int64) error {
	f.settled += d
	return nil
}

func TestReserve(t *testing.T) {
	ctx := context.Background()
	lim := &fakeLimiter{ok: true}
	g := &Gateway{Rates: Rates{"*": 100}, Limiter: lim}
	res, err := g.Reserve(ctx, domain.Call{Tenant: "t1"}, "standard", 40)
	if err != nil || res == nil {
		t.Fatal(err)
	}
	res.Settle(ctx, 55)
	if lim.settled != 15 {
		t.Fatalf("settled %d", lim.settled)
	}
	lim.ok = false
	_, err = g.Reserve(ctx, domain.Call{Tenant: "t1"}, "standard", 40)
	var ue *domain.UserError
	if !errors.As(err, &ue) || ue.Status != 429 || ue.RetryAfter != 3 {
		t.Fatalf("full bucket: %v", err)
	}
	// A limiter outage lets the call through.
	lim.err = errors.New("redis down")
	if res, err := g.Reserve(ctx, domain.Call{Tenant: "t1"}, "standard", 40); err != nil || res != nil {
		t.Fatalf("outage: %v %v", res, err)
	}
}

type creds struct {
	r     *ports.Resolved
	err   error
	calls int
}

func (c *creds) Configured() bool { return true }
func (c *creds) Resolve(context.Context, string) (*ports.Resolved, error) {
	c.calls++
	return c.r, c.err
}
func (c *creds) RecordUsage(context.Context, string, string, int64, int64) error { return nil }

func TestKeys(t *testing.T) {
	ctx := context.Background()
	c := &creds{r: &ports.Resolved{APIKey: "sk-tenant", Source: "tenant"}}
	k := NewKeys(c, map[string]string{"anthropic": "sk-platform", "local": "lk"})
	key, src, err := k.For(ctx, "t1", "anthropic")
	if err != nil || key != "sk-tenant" || src != domain.KeyTenant {
		t.Fatalf("tenant key: %q %q %v", key, src, err)
	}
	_, _, _ = k.For(ctx, "t1", "anthropic")
	if c.calls != 1 {
		t.Fatalf("not cached: %d lookups", c.calls)
	}
	if key, src, _ := k.For(ctx, "t1", "local"); key != "lk" || src != domain.KeyPlatform {
		t.Fatalf("local key: %q %q", key, src)
	}
	c.r = &ports.Resolved{NotConfigured: true}
	k.cache = map[string]resolvedAt{}
	var ue *domain.UserError
	if _, _, err := k.For(ctx, "t2", "anthropic"); !errors.As(err, &ue) || ue.Status != 403 {
		t.Fatalf("not configured: %v", err)
	}
	c.r, c.err = nil, errors.New("auth-service down")
	if key, src, err := k.For(ctx, "", "anthropic"); err != nil || key != "sk-platform" || src != domain.KeyPlatform {
		t.Fatalf("platform fallback: %q %q %v", key, src, err)
	}
	if _, _, err := k.For(ctx, "t3", "anthropic"); !errors.As(err, &ue) || ue.Status != 503 {
		t.Fatalf("tenant during outage: %v", err)
	}
}

func TestRedact(t *testing.T) {
	awsKey := "AKIA" + "ABCDEFGHIJKLMNOP" // split, or secret scanners report it
	in := `key sk-ant-api03-abcdefghijklmnopqrstuvwxyz and ` + awsKey + `, mail ops@example.com,
Authorization: Bearer abcdefghijklmnop.qrstuv password=hunter22 "api_key": "zzzzzzzz"`
	out := Redact(in)
	for _, leak := range []string{"sk-ant-api03", awsKey, "ops@example.com", "abcdefghijklmnop.qrstuv", "hunter22", "zzzzzzzz"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q left in %q", leak, out)
		}
	}
	if got := cut("héllo", 2); got != "h…[truncated]" {
		t.Fatalf("cut split a rune: %q", got)
	}
}
