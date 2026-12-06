-- +goose Up
-- Incidents about one tenant app (from kubeopera-api's app.signal): who it
-- belongs to, a plain-language summary and the evidence behind it. Empty
-- for every other incident.
ALTER TABLE incidents.incidents
    ADD COLUMN IF NOT EXISTS app_id           TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS app_name         TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS tenant_id        TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cloud_space_id   TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS summary          TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS summary_evidence JSONB NOT NULL DEFAULT '[]';

CREATE INDEX IF NOT EXISTS idx_incidents_open_app ON incidents.incidents (app_id)
    WHERE app_id <> '' AND status <> 'resolved';
CREATE INDEX IF NOT EXISTS idx_incidents_tenant ON incidents.incidents (tenant_id)
    WHERE tenant_id <> '';

-- Every app change kubeopera-api announces (app.deployed), kept so an
-- incident can show what changed shortly before it started.
CREATE TABLE IF NOT EXISTS incidents.app_changes (
    event_id       TEXT PRIMARY KEY,
    app_id         TEXT        NOT NULL,
    app_name       TEXT        NOT NULL DEFAULT '',
    tenant_id      TEXT        NOT NULL DEFAULT '',
    cloud_space_id TEXT        NOT NULL DEFAULT '',
    kind           TEXT        NOT NULL DEFAULT '',
    version        TEXT        NOT NULL DEFAULT '',
    image          TEXT        NOT NULL DEFAULT '',
    commit_sha     TEXT        NOT NULL DEFAULT '',
    actor_email    TEXT        NOT NULL DEFAULT '',
    occurred_at    TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_app_changes_app_time ON incidents.app_changes (app_id, occurred_at DESC);

-- +goose Down
DROP TABLE IF EXISTS incidents.app_changes;
DROP INDEX IF EXISTS incidents.idx_incidents_tenant;
DROP INDEX IF EXISTS incidents.idx_incidents_open_app;
ALTER TABLE incidents.incidents
    DROP COLUMN IF EXISTS summary_evidence,
    DROP COLUMN IF EXISTS summary,
    DROP COLUMN IF EXISTS cloud_space_id,
    DROP COLUMN IF EXISTS tenant_id,
    DROP COLUMN IF EXISTS app_name,
    DROP COLUMN IF EXISTS app_id;
