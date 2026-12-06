-- +goose Up
-- +goose StatementBegin
ALTER TABLE build_configs ADD COLUMN IF NOT EXISTS git_secret_name VARCHAR(255) NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE build_configs DROP COLUMN IF EXISTS git_secret_name;
-- +goose StatementEnd
