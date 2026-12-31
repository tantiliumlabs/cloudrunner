-- +goose Up
-- +goose StatementBegin
-- Per-environment gitops pin changes of platform pipeline runs (previous
-- and deployed pin, commit, reverted), for rollout checks and reverts.
ALTER TABLE pipeline_executions ADD COLUMN IF NOT EXISTS gitops_deploys JSONB NOT NULL DEFAULT '{}';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE pipeline_executions DROP COLUMN IF EXISTS gitops_deploys;
-- +goose StatementEnd
