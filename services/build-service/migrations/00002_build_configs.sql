-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS build_configs (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       VARCHAR(255) NOT NULL,
    app_id          VARCHAR(255) NOT NULL,
    cloud_space_id  VARCHAR(255) NOT NULL,
    repository      VARCHAR(500) NOT NULL,
    branch          VARCHAR(255) NOT NULL DEFAULT 'main',
    dockerfile_path VARCHAR(500) NOT NULL DEFAULT 'Dockerfile',
    build_context   VARCHAR(500) NOT NULL DEFAULT '.',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
-- Mirrors cicd-gateway's FindPipelineByRepository precedent: first
-- registration of a given (repository, branch) pair "owns" its webhook
-- events -- an inherent limit of the webhook-correlation model, not
-- something this schema needs to solve.
CREATE UNIQUE INDEX IF NOT EXISTS idx_build_configs_repo_branch ON build_configs (repository, branch);
CREATE INDEX IF NOT EXISTS idx_build_configs_tenant ON build_configs (tenant_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS build_configs;
-- +goose StatementEnd
