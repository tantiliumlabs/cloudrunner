-- +goose Up
-- AG-5: runs are executed from a durable queue (River, tables created by its
-- own migrator), and every model call is metered with its cost.

-- Runs that were in flight under the old in-process executor will never
-- finish once their pod is replaced.
UPDATE agents.runs
   SET status = 'failed',
       summary = 'interrupted: agent-runtime was upgraded while this run was in progress',
       finished_at = NOW()
 WHERE status IN ('pending', 'running');

ALTER TABLE agents.runs
    ADD COLUMN input_tokens       BIGINT        NOT NULL DEFAULT 0,
    ADD COLUMN output_tokens      BIGINT        NOT NULL DEFAULT 0,
    ADD COLUMN cache_read_tokens  BIGINT        NOT NULL DEFAULT 0,
    ADD COLUMN cache_write_tokens BIGINT        NOT NULL DEFAULT 0,
    ADD COLUMN cost_usd           NUMERIC(14,6) NOT NULL DEFAULT 0,
    ADD COLUMN model              TEXT          NOT NULL DEFAULT '',
    ADD COLUMN attempts           INT           NOT NULL DEFAULT 0;

-- One automatic run per agent and cluster at a time: an insight storm must not
-- start a run per message.
CREATE UNIQUE INDEX uq_runs_one_active_auto
    ON agents.runs (agent_type, cluster_id)
 WHERE trigger = 'auto' AND status IN ('pending', 'running');

-- llm-gateway owns this table as llm_gateway.usage (decision L5) and leaves a
-- view under this name. On a fresh database where the gateway migrated first,
-- the view is already here and the table is not created.
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regclass('agents.llm_usage') IS NULL THEN
        CREATE TABLE agents.llm_usage (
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
        CREATE INDEX idx_llm_usage_tenant_time ON agents.llm_usage (tenant_id, created_at);
        CREATE INDEX idx_llm_usage_time ON agents.llm_usage (created_at);
        CREATE INDEX idx_llm_usage_run ON agents.llm_usage (run_id) WHERE run_id <> '';
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS agents.llm_usage;
DROP INDEX IF EXISTS agents.uq_runs_one_active_auto;
ALTER TABLE agents.runs
    DROP COLUMN IF EXISTS input_tokens,
    DROP COLUMN IF EXISTS output_tokens,
    DROP COLUMN IF EXISTS cache_read_tokens,
    DROP COLUMN IF EXISTS cache_write_tokens,
    DROP COLUMN IF EXISTS cost_usd,
    DROP COLUMN IF EXISTS model,
    DROP COLUMN IF EXISTS attempts;
