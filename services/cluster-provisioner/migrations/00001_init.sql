-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS provision_jobs (
    id                     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cluster_id             VARCHAR(255) NOT NULL,
    topology               VARCHAR(50)  NOT NULL,
    provider               VARCHAR(50)  NOT NULL,
    region                 VARCHAR(100) NOT NULL,
    node_count             INTEGER      NOT NULL DEFAULT 0,
    instance_type          VARCHAR(100) NOT NULL DEFAULT '',
    kubernetes_version     VARCHAR(50)  NOT NULL DEFAULT '',
    credential_id          VARCHAR(255) NOT NULL,
    terraform_environment  VARCHAR(255) NOT NULL,
    status                 VARCHAR(50)  NOT NULL DEFAULT 'queued',
    message                TEXT         NOT NULL DEFAULT '',
    job_name               VARCHAR(255) NOT NULL DEFAULT '',
    kubeconfig_secret_name VARCHAR(255) NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    finished_at            TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_provision_jobs_cluster ON provision_jobs (cluster_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS provision_jobs;
-- +goose StatementEnd
