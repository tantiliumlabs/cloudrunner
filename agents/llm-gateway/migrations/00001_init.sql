-- +goose Up
-- Decision L5 (22 Dec 2026): the gateway owns the usage table. agent-runtime's
-- agents.llm_usage moves here as llm_gateway.usage, and a view keeps the old
-- name working for agent-runtime's writes and AI Spend reads until they go
-- through the gateway (G2). On a database where agent-runtime has not run
-- yet, the table is created here and agent-runtime's own migration skips it.
CREATE SCHEMA IF NOT EXISTS llm_gateway;
CREATE SCHEMA IF NOT EXISTS agents;

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                WHERE n.nspname = 'agents' AND c.relname = 'llm_usage' AND c.relkind = 'r') THEN
        -- Indexes and the id sequence move with the table.
        ALTER TABLE agents.llm_usage SET SCHEMA llm_gateway;
        ALTER TABLE llm_gateway.llm_usage RENAME TO usage;
    ELSIF to_regclass('llm_gateway.usage') IS NULL THEN
        CREATE TABLE llm_gateway.usage (
            id                 BIGSERIAL     PRIMARY KEY,
            created_at         TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
            tenant_id          TEXT          NOT NULL DEFAULT '',
            kind               TEXT          NOT NULL,
            run_id             TEXT          NOT NULL DEFAULT '',
            agent_type         TEXT          NOT NULL DEFAULT '',
            model              TEXT          NOT NULL,
            input_tokens       BIGINT        NOT NULL DEFAULT 0,
            output_tokens      BIGINT        NOT NULL DEFAULT 0,
            cache_read_tokens  BIGINT        NOT NULL DEFAULT 0,
            cache_write_tokens BIGINT        NOT NULL DEFAULT 0,
            cost_usd           NUMERIC(14,6) NOT NULL DEFAULT 0,
            priced             BOOLEAN       NOT NULL DEFAULT TRUE
        );
        CREATE INDEX idx_llm_usage_tenant_time ON llm_gateway.usage (tenant_id, created_at);
        CREATE INDEX idx_llm_usage_time ON llm_gateway.usage (created_at);
        CREATE INDEX idx_llm_usage_run ON llm_gateway.usage (run_id) WHERE run_id <> '';
    END IF;
END $$;
-- +goose StatementEnd

-- agent_type keeps its name for the view; it holds the agent ID.
ALTER TABLE llm_gateway.usage
    ADD COLUMN IF NOT EXISTS caller     TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS alias      TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS operation  TEXT   NOT NULL DEFAULT 'chat',
    ADD COLUMN IF NOT EXISTS key_source TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS status     TEXT   NOT NULL DEFAULT 'ok',
    ADD COLUMN IF NOT EXISTS latency_ms BIGINT NOT NULL DEFAULT 0;

-- The old name, with the old columns only. A simple view takes inserts, and
-- columns an insert leaves out get the table's defaults.
CREATE OR REPLACE VIEW agents.llm_usage AS
SELECT id, created_at, tenant_id, kind, run_id, agent_type, model,
       input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
       cost_usd, priced
  FROM llm_gateway.usage;

-- Prompts and completions, only for agents capture is switched on for.
-- Redacted before they are stored; deleted after LLM_CAPTURE_RETENTION_DAYS.
CREATE TABLE llm_gateway.captures (
    id         BIGSERIAL   PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    tenant_id  TEXT        NOT NULL DEFAULT '',
    agent_id   TEXT        NOT NULL DEFAULT '',
    run_id     TEXT        NOT NULL DEFAULT '',
    model      TEXT        NOT NULL,
    request    TEXT        NOT NULL,
    completion TEXT        NOT NULL
);
CREATE INDEX idx_captures_time ON llm_gateway.captures (created_at);
CREATE INDEX idx_captures_run ON llm_gateway.captures (run_id) WHERE run_id <> '';

-- +goose Down
DROP TABLE IF EXISTS llm_gateway.captures;
DROP VIEW IF EXISTS agents.llm_usage;
ALTER TABLE llm_gateway.usage
    DROP COLUMN IF EXISTS caller,
    DROP COLUMN IF EXISTS alias,
    DROP COLUMN IF EXISTS operation,
    DROP COLUMN IF EXISTS key_source,
    DROP COLUMN IF EXISTS status,
    DROP COLUMN IF EXISTS latency_ms;
ALTER TABLE llm_gateway.usage RENAME TO llm_usage;
ALTER TABLE llm_gateway.llm_usage SET SCHEMA agents;
