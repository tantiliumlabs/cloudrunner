-- +goose Up
-- +goose StatementBegin
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS tenant_id VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS report_token_hash VARCHAR(255) NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_pipelines_tenant ON pipelines (tenant_id);

-- Every real webhook/report call so far always inserted a fresh
-- DB-generated stage id (no caller ever supplies one), so ON CONFLICT (id)
-- never matched an existing row -- calling PATCH .../runs/{id} once per CI
-- job, as a real integration naturally would, always inserted a new stage
-- row instead of updating "build"/"test"/etc. in place. Keying on
-- (pipeline_run_id, name) instead is what makes incremental per-stage
-- reporting actually work.
ALTER TABLE stage_runs ADD CONSTRAINT stage_runs_run_name_uniq UNIQUE (pipeline_run_id, name);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE stage_runs DROP CONSTRAINT IF EXISTS stage_runs_run_name_uniq;
DROP INDEX IF EXISTS idx_pipelines_tenant;
ALTER TABLE pipelines DROP COLUMN IF EXISTS report_token_hash;
ALTER TABLE pipelines DROP COLUMN IF EXISTS tenant_id;
-- +goose StatementEnd
