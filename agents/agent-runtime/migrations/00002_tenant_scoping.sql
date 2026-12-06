-- +goose Up
ALTER TABLE agents.runs ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agents.runs ADD COLUMN target_namespace TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_runs_tenant_id ON agents.runs(tenant_id);

-- +goose Down
DROP INDEX IF EXISTS agents.idx_runs_tenant_id;
ALTER TABLE agents.runs DROP COLUMN IF EXISTS target_namespace;
ALTER TABLE agents.runs DROP COLUMN IF EXISTS tenant_id;
