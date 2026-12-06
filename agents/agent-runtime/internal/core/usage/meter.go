package usage

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// QuotaReporter records host-key usage against a tenant's quota in
// auth-service.
type QuotaReporter interface {
	RecordUsage(ctx context.Context, tenantID, provider string, inputTokens, outputTokens int64) error
}

// Meter records every model call (Router.Meter) and keeps the host-key quota
// in auth-service current.
type Meter struct {
	repo   ports.UsageRepository
	prices Prices
	quota  QuotaReporter
	now    func() time.Time

	warnOnce sync.Map // models already warned about as unpriced
}

func NewMeter(repo ports.UsageRepository, prices Prices, quota QuotaReporter) *Meter {
	return &Meter{repo: repo, prices: prices, quota: quota, now: time.Now}
}

// Record stores one call. It never fails the call: metering problems are
// logged.
func (m *Meter) Record(ctx context.Context, req *llm.Request, model string, u llm.Usage) {
	if u == (llm.Usage{}) {
		return
	}
	a := From(ctx)
	if a == nil {
		a = &Attribution{Kind: domain.UsageRun, TenantID: req.Tenant}
	}
	cost, priced := m.prices.Cost(model, u)
	if !priced {
		if _, seen := m.warnOnce.LoadOrStore(model, true); !seen {
			slog.Warn("model has no price; its calls are metered at $0 -- add it to LLM_PRICES", "model", model)
		}
	}
	row := &domain.LLMUsage{
		CreatedAt: m.now().UTC(), TenantID: a.TenantID, Kind: a.Kind, RunID: a.RunID, AgentType: a.AgentType,
		Model: model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
		CostUSD: cost, Priced: priced,
	}
	// The call already happened: record it even if the caller's context is
	// cancelled.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := m.repo.RecordUsage(wctx, row); err != nil {
		slog.Error("record llm usage", "model", model, "run", a.RunID, "err", err)
	}

	provider, _ := llm.SplitRef(model)
	if a.HostKey && a.TenantID != "" && provider == "anthropic" && m.quota != nil {
		in := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
		go func() {
			qctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := m.quota.RecordUsage(qctx, a.TenantID, provider, in, u.OutputTokens); err != nil {
				slog.Warn("report host-key usage to auth-service", "tenant", a.TenantID, "err", err)
			}
		}()
	}
}
