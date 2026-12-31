-- +goose Up
-- +goose StatementBegin
-- Platform pipelines: Docker build arguments and a suffix for the image tag,
-- so one repository can build an image per environment (the dashboard's
-- production image has its own NEXT_PUBLIC_* values).
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS build_args JSONB NOT NULL DEFAULT '{}';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS tag_suffix VARCHAR(32) NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE pipelines DROP COLUMN IF EXISTS tag_suffix;
ALTER TABLE pipelines DROP COLUMN IF EXISTS build_args;
-- +goose StatementEnd
