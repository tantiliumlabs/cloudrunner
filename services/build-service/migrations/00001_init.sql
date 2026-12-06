-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS builds (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       VARCHAR(255) NOT NULL,
    app_id          VARCHAR(255) NOT NULL,
    cloud_space_id  VARCHAR(255) NOT NULL,
    repository      VARCHAR(500) NOT NULL,
    branch          VARCHAR(255) NOT NULL DEFAULT 'main',
    commit          VARCHAR(255) NOT NULL DEFAULT '',
    dockerfile_path VARCHAR(500) NOT NULL DEFAULT 'Dockerfile',
    build_context   VARCHAR(500) NOT NULL DEFAULT '.',
    status          VARCHAR(50)  NOT NULL DEFAULT 'queued',
    image_ref       VARCHAR(500) NOT NULL DEFAULT '',
    job_name        VARCHAR(255) NOT NULL DEFAULT '',
    error           TEXT         NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_builds_tenant ON builds (tenant_id);
CREATE INDEX IF NOT EXISTS idx_builds_app ON builds (app_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS builds;
-- +goose StatementEnd
