// Package postgres keeps the gateway's usage rows and captures, and reads the
// monthly caps staff set in Symphony.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/migrations"
)

// Store implements ports.UsageStore, ports.LimitStore and ports.CaptureStore.
type Store struct{ db *bun.DB }

// Open connects to dsn.
func Open(dsn string) *Store {
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	sqldb.SetMaxOpenConns(10)
	return &Store{db: bun.NewDB(sqldb, pgdialect.New())}
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Migrate applies the schema.
func (s *Store) Migrate(ctx context.Context) error {
	goose.SetBaseFS(migrations.FS)
	// Its own bookkeeping table, never shared with another service.
	goose.SetTableName("llm_gateway.goose_db_version")
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS llm_gateway`); err != nil {
		return err
	}
	return goose.UpContext(ctx, s.db.DB, ".")
}

type usageRow struct {
	bun.BaseModel    `bun:"table:llm_gateway.usage"`
	ID               int64     `bun:"id,pk,autoincrement"`
	CreatedAt        time.Time `bun:"created_at"`
	TenantID         string    `bun:"tenant_id"`
	Kind             string    `bun:"kind"`
	RunID            string    `bun:"run_id"`
	AgentType        string    `bun:"agent_type"`
	Model            string    `bun:"model"`
	InputTokens      int64     `bun:"input_tokens"`
	OutputTokens     int64     `bun:"output_tokens"`
	CacheReadTokens  int64     `bun:"cache_read_tokens"`
	CacheWriteTokens int64     `bun:"cache_write_tokens"`
	CostUSD          float64   `bun:"cost_usd"`
	Priced           bool      `bun:"priced"`
	Caller           string    `bun:"caller"`
	Alias            string    `bun:"alias"`
	Operation        string    `bun:"operation"`
	KeySource        string    `bun:"key_source"`
	Status           string    `bun:"status"`
	LatencyMS        int64     `bun:"latency_ms"`
}

// RecordUsage stores one metered call.
func (s *Store) RecordUsage(ctx context.Context, u *domain.Usage) error {
	row := &usageRow{
		CreatedAt: u.CreatedAt, TenantID: u.TenantID, Kind: string(u.Kind), RunID: u.RunID, AgentType: u.AgentID,
		Model: u.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
		CostUSD: u.CostUSD, Priced: u.Priced, Caller: u.Caller, Alias: u.Alias, Operation: string(u.Operation),
		KeySource: string(u.KeySource), Status: u.Status, LatencyMS: u.LatencyMS,
	}
	_, err := s.db.NewInsert().Model(row).Exec(ctx)
	return err
}

// SpendSince sums cost for a tenant ("" is the platform) since t.
func (s *Store) SpendSince(ctx context.Context, tenant string, t time.Time) (float64, error) {
	var usd float64
	err := s.db.NewSelect().TableExpr("llm_gateway.usage").
		ColumnExpr("COALESCE(SUM(cost_usd), 0)::float8").
		Where("tenant_id = ?", tenant).Where("created_at >= ?", t).
		Scan(ctx, &usd)
	return usd, err
}

// RunUsage sums a run's metered tokens and cost.
func (s *Store) RunUsage(ctx context.Context, runID string) (int64, float64, error) {
	var row struct {
		Tokens int64   `bun:"tokens"`
		USD    float64 `bun:"usd"`
	}
	err := s.db.NewSelect().TableExpr("llm_gateway.usage").
		ColumnExpr("COALESCE(SUM(input_tokens + output_tokens + cache_read_tokens + cache_write_tokens), 0)::bigint AS tokens").
		ColumnExpr("COALESCE(SUM(cost_usd), 0)::float8 AS usd").
		Where("run_id = ?", runID).
		Scan(ctx, &row)
	return row.Tokens, row.USD, err
}

// ListSpendLimits reads agent-runtime's spend_limits table, which Symphony
// edits. Before agent-runtime has created it there are no limits.
func (s *Store) ListSpendLimits(ctx context.Context) ([]domain.SpendLimit, error) {
	var rows []struct {
		Scope      string  `bun:"scope"`
		MonthlyUSD float64 `bun:"monthly_usd"`
	}
	err := s.db.NewSelect().TableExpr("agents.spend_limits").
		ColumnExpr("scope").ColumnExpr("monthly_usd::float8 AS monthly_usd").
		Scan(ctx, &rows)
	var pgErr pgdriver.Error
	if errors.As(err, &pgErr) && pgErr.Field('C') == "42P01" { // undefined_table
		return nil, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	out := make([]domain.SpendLimit, len(rows))
	for i, r := range rows {
		out[i] = domain.SpendLimit{Scope: r.Scope, MonthlyUSD: r.MonthlyUSD}
	}
	return out, nil
}

type captureRow struct {
	bun.BaseModel `bun:"table:llm_gateway.captures"`
	ID            int64     `bun:"id,pk,autoincrement"`
	CreatedAt     time.Time `bun:"created_at"`
	TenantID      string    `bun:"tenant_id"`
	AgentID       string    `bun:"agent_id"`
	RunID         string    `bun:"run_id"`
	Model         string    `bun:"model"`
	Request       string    `bun:"request"`
	Completion    string    `bun:"completion"`
}

// SaveCapture stores one capture.
func (s *Store) SaveCapture(ctx context.Context, c *domain.Capture) error {
	_, err := s.db.NewInsert().Model(&captureRow{CreatedAt: c.CreatedAt, TenantID: c.TenantID, AgentID: c.AgentID,
		RunID: c.RunID, Model: c.Model, Request: c.Request, Completion: c.Completion}).Exec(ctx)
	return err
}

// PurgeCaptures deletes captures older than t.
func (s *Store) PurgeCaptures(ctx context.Context, t time.Time) (int64, error) {
	res, err := s.db.NewDelete().TableExpr("llm_gateway.captures").Where("created_at < ?", t).Exec(ctx)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
