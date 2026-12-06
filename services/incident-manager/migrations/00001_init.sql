-- +goose Up
CREATE SCHEMA IF NOT EXISTS incidents;

CREATE TABLE IF NOT EXISTS incidents.incidents (
    id               TEXT PRIMARY KEY,
    cluster_id       TEXT NOT NULL,
    title            TEXT NOT NULL DEFAULT '',
    description      TEXT NOT NULL DEFAULT '',
    severity         TEXT NOT NULL DEFAULT 'medium',
    status           TEXT NOT NULL DEFAULT 'open',
    category         TEXT NOT NULL DEFAULT 'performance',
    affected_service TEXT NOT NULL DEFAULT '',
    namespace        TEXT NOT NULL DEFAULT '',
    source_event_ids TEXT[] NOT NULL DEFAULT '{}',
    runbook_id       TEXT NOT NULL DEFAULT '',
    assigned_to      TEXT NOT NULL DEFAULT '',
    post_mortem_url  TEXT NOT NULL DEFAULT '',
    mttr_secs        BIGINT NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    acknowledged_at  TIMESTAMPTZ,
    mitigated_at     TIMESTAMPTZ,
    resolved_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_incidents_cluster_id  ON incidents.incidents (cluster_id);
CREATE INDEX IF NOT EXISTS idx_incidents_status      ON incidents.incidents (status);
CREATE INDEX IF NOT EXISTS idx_incidents_severity    ON incidents.incidents (severity);
CREATE INDEX IF NOT EXISTS idx_incidents_created_at  ON incidents.incidents (created_at DESC);

CREATE TABLE IF NOT EXISTS incidents.incident_events (
    id          TEXT PRIMARY KEY,
    incident_id TEXT NOT NULL REFERENCES incidents.incidents (id) ON DELETE CASCADE,
    event_type  TEXT NOT NULL DEFAULT 'note',
    message     TEXT NOT NULL DEFAULT '',
    author      TEXT NOT NULL DEFAULT 'system',
    metadata    JSONB NOT NULL DEFAULT '{}',
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_incident_events_incident ON incidents.incident_events (incident_id);
CREATE INDEX IF NOT EXISTS idx_incident_events_time     ON incidents.incident_events (occurred_at ASC);

CREATE TABLE IF NOT EXISTS incidents.runbooks (
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL,
    name         TEXT NOT NULL,
    category     TEXT NOT NULL DEFAULT 'performance',
    description  TEXT NOT NULL DEFAULT '',
    steps        JSONB NOT NULL DEFAULT '[]',
    auto_execute BOOLEAN NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_runbooks_cluster ON incidents.runbooks (cluster_id);

-- +goose Down
DROP TABLE IF EXISTS incidents.incident_events;
DROP TABLE IF EXISTS incidents.incidents;
DROP TABLE IF EXISTS incidents.runbooks;
DROP SCHEMA IF EXISTS incidents;
