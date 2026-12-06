-- +goose Up
-- Who changed which app, how, and when. Kubernetes deployment history
-- (ReplicaSets) has no author, so this is the record behind "last deploy by"
-- on the cloudspace home and the change feed incidents correlate against.
-- Written as a non-fatal side effect of app create/update/rollback/scale and
-- CI image updates; no existing table or query changes.
CREATE TABLE IF NOT EXISTS app_deploy_events (
    id             VARCHAR(36)  PRIMARY KEY,
    app_id         VARCHAR(255) NOT NULL,
    app_name       VARCHAR(255) NOT NULL DEFAULT '',
    tenant_id      VARCHAR(255) NOT NULL DEFAULT '',
    cloud_space_id VARCHAR(255) NOT NULL DEFAULT '',
    kind           VARCHAR(32)  NOT NULL,
    version        VARCHAR(255) NOT NULL DEFAULT '',
    image          TEXT         NOT NULL DEFAULT '',
    commit_sha     VARCHAR(64)  NOT NULL DEFAULT '',
    actor_kind     VARCHAR(16)  NOT NULL,
    actor_id       VARCHAR(255) NOT NULL DEFAULT '',
    actor_email    VARCHAR(255) NOT NULL DEFAULT '',
    detail         JSONB        NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_app_deploy_events_app_time
    ON app_deploy_events (app_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_deploy_events_tenant_space_time
    ON app_deploy_events (tenant_id, cloud_space_id, created_at DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_app_deploy_events_tenant_space_time;
DROP INDEX IF EXISTS idx_app_deploy_events_app_time;
DROP TABLE IF EXISTS app_deploy_events;
