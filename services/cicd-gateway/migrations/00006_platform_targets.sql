-- +goose Up
-- +goose StatementBegin
-- Platform pipelines: their own image repository, and environments that
-- deploy by pinning the image in a gitops overlay (target = 'gitops').
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS image_repo VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS target VARCHAR(20) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS gitops_repository VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS gitops_branch VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS gitops_path VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS image_name VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipeline_environments ADD COLUMN IF NOT EXISTS deployment VARCHAR(253) NOT NULL DEFAULT '';
-- Platform environments have no tenant app.
ALTER TABLE pipeline_environments ALTER COLUMN cloud_space_id SET DEFAULT '';
ALTER TABLE pipeline_environments ALTER COLUMN app_id SET DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE pipeline_environments ALTER COLUMN app_id DROP DEFAULT;
ALTER TABLE pipeline_environments ALTER COLUMN cloud_space_id DROP DEFAULT;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS deployment;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS image_name;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS gitops_path;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS gitops_branch;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS gitops_repository;
ALTER TABLE pipeline_environments DROP COLUMN IF EXISTS target;
ALTER TABLE pipelines DROP COLUMN IF EXISTS image_repo;
-- +goose StatementEnd
