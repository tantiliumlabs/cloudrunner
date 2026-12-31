package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

// These tests need an empty database: LLM_GATEWAY_TEST_DATABASE_URL.

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("LLM_GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LLM_GATEWAY_TEST_DATABASE_URL")
	}
	s := Open(dsn)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	for _, q := range []string{`DROP SCHEMA IF EXISTS llm_gateway CASCADE`, `DROP SCHEMA IF EXISTS agents CASCADE`} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func exec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// agent-runtime's tables as its migrations 00001-00005 leave them.
const agentRuntimeTables = `
CREATE SCHEMA agents;
CREATE TABLE agents.llm_usage (
    id BIGSERIAL PRIMARY KEY, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    tenant_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '',
    agent_type TEXT NOT NULL DEFAULT '', model TEXT NOT NULL,
    input_tokens BIGINT NOT NULL DEFAULT 0, output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0, cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd NUMERIC(14,6) NOT NULL DEFAULT 0, priced BOOLEAN NOT NULL DEFAULT TRUE);
CREATE INDEX idx_llm_usage_tenant_time ON agents.llm_usage (tenant_id, created_at);
CREATE TABLE agents.spend_limits (scope TEXT PRIMARY KEY, monthly_usd NUMERIC(12,2) NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '', updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW());`

func TestMigrateMovesAgentRuntimeUsage(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	exec(t, s, agentRuntimeTables)
	exec(t, s, `INSERT INTO agents.llm_usage (tenant_id, kind, model, cost_usd) VALUES ('t1', 'run', 'anthropic/claude-opus-5-5', 1.5)`)
	exec(t, s, `INSERT INTO agents.spend_limits (scope, monthly_usd) VALUES ('t1', 20), ('platform', 500)`)

	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := s.db.QueryRowContext(ctx, `SELECT relkind::text FROM pg_class WHERE oid = 'agents.llm_usage'::regclass`).Scan(&kind); err != nil || kind != "v" {
		t.Fatalf("agents.llm_usage should be a view: %q %v", kind, err)
	}
	// agent-runtime keeps writing the old name: the id and the new columns
	// take the table's defaults.
	exec(t, s, `INSERT INTO agents.llm_usage (tenant_id, kind, model, cost_usd) VALUES ('t1', 'chat', 'anthropic/claude-sonnet-5-5', 2)`)
	exec(t, s, `INSERT INTO agents.llm_usage (tenant_id, kind, model, cost_usd) VALUES ('t1', 'chat', 'x', 0) RETURNING id`)
	exec(t, s, `UPDATE agents.llm_usage SET agent_type = 'platform-assistant' WHERE kind = 'chat'`)

	if err := s.RecordUsage(ctx, &domain.Usage{CreatedAt: time.Now(), TenantID: "t1", Kind: domain.UsageService, Model: "local/qwen",
		CostUSD: 0.25, Priced: true, Caller: "kubeopera-core/rca-engine", Alias: "fast", Operation: domain.OpChat, KeySource: domain.KeyPlatform, Status: "ok", LatencyMS: 120}); err != nil {
		t.Fatal(err)
	}
	usd, err := s.SpendSince(ctx, "t1", time.Now().Add(-time.Hour))
	if err != nil || usd != 3.75 {
		t.Fatalf("spend %v %v", usd, err)
	}
	var n int
	var op, status string
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), min(operation), min(status) FROM llm_gateway.usage WHERE caller = ''`).Scan(&n, &op, &status); err != nil || n != 3 || op != "chat" || status != "ok" {
		t.Fatalf("old rows and view inserts: %d %q %q %v", n, op, status, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM agents.llm_usage`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("view sees %d rows: %v", n, err)
	}
	limits, err := s.ListSpendLimits(ctx)
	if err != nil || len(limits) != 2 {
		t.Fatalf("limits %v %v", limits, err)
	}
	// Running again changes nothing.
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateFreshDatabase(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Before agent-runtime has created spend_limits there are no limits.
	if l, err := s.ListSpendLimits(ctx); err != nil || len(l) != 0 {
		t.Fatalf("limits %v %v", l, err)
	}
	// agent-runtime's guarded migration then leaves the view alone.
	exec(t, s, `DO $$ BEGIN IF to_regclass('agents.llm_usage') IS NULL THEN CREATE TABLE agents.llm_usage (id int); END IF; END $$`)
	exec(t, s, `INSERT INTO agents.llm_usage (kind, model) VALUES ('run', 'm')`)
	if err := s.SaveCapture(ctx, &domain.Capture{CreatedAt: time.Now().Add(-48 * time.Hour), Model: "m", Request: "q", Completion: "a"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PurgeCaptures(ctx, time.Now().Add(-24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("purge %d %v", n, err)
	}
}
