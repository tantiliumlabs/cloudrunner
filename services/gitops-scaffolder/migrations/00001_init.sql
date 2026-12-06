-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS scaffold_jobs (
    id                            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cluster_id                    VARCHAR(255) NOT NULL,
    slug                          VARCHAR(255) NOT NULL,
    domain                        VARCHAR(255) NOT NULL,
    region                        VARCHAR(100) NOT NULL DEFAULT '',
    target_kubeconfig_secret_ref  VARCHAR(255) NOT NULL,
    git_repo_url                  VARCHAR(500) NOT NULL DEFAULT '',
    git_credential_secret_ref     VARCHAR(255) NOT NULL DEFAULT '',
    git_branch                    VARCHAR(100) NOT NULL DEFAULT 'main',
    registry_pull_secret_ref      VARCHAR(255) NOT NULL DEFAULT '',
    status                        VARCHAR(50)  NOT NULL DEFAULT 'queued',
    message                       TEXT         NOT NULL DEFAULT '',
    job_name                      VARCHAR(255) NOT NULL DEFAULT '',
    gitops_path                   VARCHAR(500) NOT NULL DEFAULT '',
    created_at                    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at                    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    finished_at                   TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_scaffold_jobs_cluster ON scaffold_jobs (cluster_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS scaffold_jobs;
-- +goose StatementEnd
