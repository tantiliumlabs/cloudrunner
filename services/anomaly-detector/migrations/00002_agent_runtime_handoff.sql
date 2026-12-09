-- +goose Up
-- AG-9: anomalies are handed to agent-runtime as automatic runs instead of
-- being healed here. A remediation log now records the run it started (or
-- why none was started) rather than an action this service took.
ALTER TABLE anomaly.remediation_logs
    ADD COLUMN IF NOT EXISTS run_id    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS note      TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE anomaly.remediation_logs
    DROP COLUMN IF EXISTS run_id,
    DROP COLUMN IF EXISTS tenant_id,
    DROP COLUMN IF EXISTS note;
