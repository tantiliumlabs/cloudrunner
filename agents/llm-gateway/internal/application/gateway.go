package application

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// Gateway is the policy every call goes through: route, budget, rate limit,
// key, breaker, then metering. The HTTP adapter drives it.
type Gateway struct {
	Routes   Routes
	Keys     *Keys
	Budget   *Budget
	Rates    Rates
	Limiter  ports.RateLimiter // nil: no rate limits
	Breakers *Breakers
	Prices   Prices
	Usage    ports.UsageStore
	Creds    ports.Credentials // for host-key quota reports; may be nil
	Capture  *Capture          // nil: never capture
	Obs      ports.Observer

	warnOnce sync.Map // models already warned about as unpriced
}

func (g *Gateway) obs() ports.Observer {
	if g.Obs == nil {
		return ports.NopObserver{}
	}
	return g.Obs
}

// Plan resolves what a call asked for and checks the budget. It returns the
// alias the call counts against and the references to try in order.
func (g *Gateway) Plan(ctx context.Context, call domain.Call) (string, []string, error) {
	alias, refs, err := g.Routes.Resolve(call.Op, call.Model)
	if err != nil {
		return "", nil, err
	}
	if g.Budget != nil {
		if err := g.Budget.Check(ctx, call); err != nil {
			return "", nil, err
		}
	}
	if err := g.checkRun(ctx, call); err != nil {
		return "", nil, err
	}
	return alias, refs, nil
}

// Fallback records a move from one model to the next.
func (g *Gateway) Fallback(from, to string) {
	slog.Info("falling back", "from", from, "to", to)
	g.obs().Fallback(from, to)
}

// Attempt is one model call that ran, for metering.
type Attempt struct {
	Alias     string
	Model     string // provider/model
	KeySource domain.KeySource
	Usage     llm.Usage
	Err       error
	Started   time.Time
	TTFT      time.Duration // time to the first byte sent to the caller, if any
}

// Record meters one attempt. It never fails the call: problems are logged.
func (g *Gateway) Record(ctx context.Context, call domain.Call, a Attempt) {
	cost, priced := g.Prices.Cost(a.Model, a.Usage)
	if !priced {
		if _, seen := g.warnOnce.LoadOrStore(a.Model, true); !seen {
			slog.Warn("model has no price; its calls are metered at $0 -- add it to LLM_PRICES", "model", a.Model)
		}
	}
	status := "ok"
	if a.Err != nil {
		status = "error"
	}
	row := &domain.Usage{
		CreatedAt: time.Now().UTC(), TenantID: call.Tenant, Kind: call.Kind, RunID: call.Run, AgentID: call.Agent,
		Model: a.Model, InputTokens: a.Usage.InputTokens, OutputTokens: a.Usage.OutputTokens,
		CacheReadTokens: a.Usage.CacheReadTokens, CacheWriteTokens: a.Usage.CacheWriteTokens,
		CostUSD: cost, Priced: priced, Caller: call.Caller, Alias: a.Alias, Operation: call.Op,
		KeySource: a.KeySource, Status: status, LatencyMS: time.Since(a.Started).Milliseconds(),
	}
	g.obs().CallDone(row, a.TTFT)
	if a.Usage == (llm.Usage{}) {
		return // nothing billed: a call refused before any tokens
	}
	if g.Budget != nil {
		g.Budget.Add(call.Tenant, cost)
	}
	// The call already happened: record it even if the caller went away.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if g.Usage != nil {
		if err := g.Usage.RecordUsage(wctx, row); err != nil {
			slog.Error("record llm usage", "model", a.Model, "tenant", call.Tenant, "run", call.Run, "err", err)
		}
	}
	provider, _ := llm.SplitRef(a.Model)
	if a.KeySource == domain.KeyHost && call.Tenant != "" && provider == "anthropic" && g.Creds != nil {
		in := a.Usage.InputTokens + a.Usage.CacheReadTokens + a.Usage.CacheWriteTokens
		go func() {
			qctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := g.Creds.RecordUsage(qctx, call.Tenant, provider, in, a.Usage.OutputTokens); err != nil {
				slog.Warn("report host-key usage to auth-service", "tenant", call.Tenant, "err", err)
			}
		}()
	}
}

// Capture records prompts and completions for the agents it is switched on
// for (LLM_CAPTURE_AGENTS, "*" for every call). Text is redacted and cut to
// MaxBytes; the store deletes it after the retention period.
type Capture struct {
	Store    ports.CaptureStore
	all      bool
	agents   map[string]bool
	MaxBytes int
}

// NewCapture returns nil when capture is off (an empty list).
func NewCapture(store ports.CaptureStore, agents string) *Capture {
	list := splitList(agents)
	if store == nil || len(list) == 0 {
		return nil
	}
	c := &Capture{Store: store, agents: map[string]bool{}, MaxBytes: 64 << 10}
	for _, a := range list {
		if a == "*" {
			c.all = true
		}
		c.agents[a] = true
	}
	return c
}

// Wants reports whether a call's content should be captured.
func (c *Capture) Wants(call domain.Call) bool {
	return c != nil && (c.all || (call.Agent != "" && c.agents[call.Agent]))
}

// Save stores one capture. Failures are logged.
func (c *Capture) Save(ctx context.Context, call domain.Call, model, request, completion string) {
	if !c.Wants(call) {
		return
	}
	cp := &domain.Capture{
		CreatedAt: time.Now().UTC(), TenantID: call.Tenant, AgentID: call.Agent, RunID: call.Run, Model: model,
		Request: cut(Redact(request), c.MaxBytes), Completion: cut(Redact(completion), c.MaxBytes),
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.Store.SaveCapture(wctx, cp); err != nil {
		slog.Warn("save capture", "err", err)
	}
}

func cut(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	// Do not split a UTF-8 sequence.
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…[truncated]"
}

var redactions = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`sk-(?:ant-)?[A-Za-z0-9_\-]{16,}`), "[REDACTED_API_KEY]"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), "[REDACTED_AWS_KEY]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), "[REDACTED_GITHUB_TOKEN]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), "[REDACTED_JWT]"},
	{regexp.MustCompile(`(?i)(bearer|basic)\s+[A-Za-z0-9._~+/=\-]{12,}`), "$1 [REDACTED]"},
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "[REDACTED_PRIVATE_KEY]"},
	{regexp.MustCompile(`(?i)\b(password|passwd|secret|api[_-]?key|token)(["']?\s*[:=]\s*["']?)[^\s"',}]{4,}`), "$1$2[REDACTED]"},
	{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "[REDACTED_EMAIL]"},
}

// Redact removes secrets and email addresses from captured text.
func Redact(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}
