-- +goose Up
-- +goose StatementBegin
-- Repository-relative globs a push must touch to trigger an argo pipeline;
-- empty = every push (the previous behaviour). Lets one monorepo carry a
-- pipeline per service.
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS paths TEXT[] NOT NULL DEFAULT '{}';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE pipelines DROP COLUMN IF EXISTS paths;
-- +goose StatementEnd
