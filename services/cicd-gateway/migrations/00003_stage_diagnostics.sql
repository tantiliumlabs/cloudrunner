-- +goose Up
-- +goose StatementBegin
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS error_message TEXT;
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS log_excerpt TEXT;
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS exit_code INT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE stage_runs DROP COLUMN IF EXISTS exit_code;
ALTER TABLE stage_runs DROP COLUMN IF EXISTS log_excerpt;
ALTER TABLE stage_runs DROP COLUMN IF EXISTS error_message;
-- +goose StatementEnd
