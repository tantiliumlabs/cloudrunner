-- +goose Up
-- +goose StatementBegin
ALTER TABLE builds ADD COLUMN IF NOT EXISTS pipeline_id VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE builds ADD COLUMN IF NOT EXISTS pipeline_run_id VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE build_configs ADD COLUMN IF NOT EXISTS pipeline_id VARCHAR(255) NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE builds DROP COLUMN IF EXISTS pipeline_id;
ALTER TABLE builds DROP COLUMN IF EXISTS pipeline_run_id;
ALTER TABLE build_configs DROP COLUMN IF EXISTS pipeline_id;
-- +goose StatementEnd
