package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

// UsageRepository stores metered model calls in agents.llm_usage.
type UsageRepository struct {
	db *bun.DB
}

func NewUsageRepository(db *bun.DB) *UsageRepository { return &UsageRepository{db: db} }

func (r *UsageRepository) RecordUsage(ctx context.Context, u *domain.LLMUsage) error {
	_, err := r.db.NewInsert().Model(u).Exec(ctx)
	return err
}

func (r *UsageRepository) SpendSince(ctx context.Context, tenantID string, since time.Time) (float64, error) {
	var spent float64
	err := r.db.NewSelect().Model((*domain.LLMUsage)(nil)).
		ColumnExpr("COALESCE(SUM(cost_usd), 0)::float8").
		Where("tenant_id = ?", tenantID).
		Where("created_at >= ?", since).
		Scan(ctx, &spent)
	return spent, err
}

var groupColumns = map[string]string{
	"tenant": "tenant_id",
	"model":  "model",
	"agent":  "agent_type",
	"kind":   "kind",
	"day":    "to_char(date_trunc('day', created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD')",
}

const totalsColumns = `COUNT(*) AS calls,
	COALESCE(SUM(input_tokens), 0) AS input_tokens,
	COALESCE(SUM(output_tokens), 0) AS output_tokens,
	COALESCE(SUM(cache_read_tokens), 0) AS cache_read_tokens,
	COALESCE(SUM(cache_write_tokens), 0) AS cache_write_tokens,
	COALESCE(SUM(cost_usd), 0)::float8 AS cost_usd,
	COUNT(*) FILTER (WHERE NOT priced) AS unpriced`

func (r *UsageRepository) Totals(ctx context.Context, q ports.UsageQuery) ([]domain.UsageTotal, error) {
	col, ok := groupColumns[q.GroupBy]
	if !ok {
		return nil, fmt.Errorf("unknown group %q", q.GroupBy)
	}
	var out []domain.UsageTotal
	sel := r.db.NewSelect().Model((*domain.LLMUsage)(nil)).
		ColumnExpr(col+" AS key").
		ColumnExpr(totalsColumns).
		Where("created_at >= ?", q.From).
		Where("created_at < ?", q.To).
		GroupExpr(col).
		OrderExpr("cost_usd DESC, key")
	if !q.AllTenants {
		sel = sel.Where("tenant_id = ?", q.TenantID)
	}
	if q.GroupBy == "day" {
		sel = sel.OrderExpr("key")
	}
	if err := sel.Scan(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *UsageRepository) RunTotals(ctx context.Context, runID string) (domain.UsageTotal, string, error) {
	var t domain.UsageTotal
	err := r.db.NewSelect().Model((*domain.LLMUsage)(nil)).
		ColumnExpr("'' AS key").
		ColumnExpr(totalsColumns).
		Where("run_id = ?", runID).
		Scan(ctx, &t)
	if err != nil {
		return t, "", err
	}
	var model string
	_ = r.db.NewSelect().Model((*domain.LLMUsage)(nil)).Column("model").
		Where("run_id = ?", runID).OrderExpr("id DESC").Limit(1).Scan(ctx, &model)
	return t, model, nil
}
