-- +goose Up
CREATE SCHEMA IF NOT EXISTS rca;

CREATE TABLE IF NOT EXISTS rca.reports (
    id                   TEXT PRIMARY KEY,
    incident_id          TEXT NOT NULL,
    root_cause           TEXT NOT NULL DEFAULT '',
    contributing_factors JSONB NOT NULL DEFAULT '[]',
    confidence           FLOAT NOT NULL DEFAULT 0,
    timeline             TEXT NOT NULL DEFAULT '',
    generated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_rca_reports_incident ON rca.reports(incident_id);

CREATE TABLE IF NOT EXISTS rca.change_events (
    id          TEXT PRIMARY KEY,
    cluster_id  TEXT NOT NULL,
    type        TEXT NOT NULL,
    resource    TEXT NOT NULL DEFAULT '',
    namespace   TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    author      TEXT NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_rca_changes_cluster ON rca.change_events(cluster_id);
CREATE INDEX idx_rca_changes_time ON rca.change_events(occurred_at DESC);

-- +goose Down
DROP TABLE IF EXISTS rca.change_events;
DROP TABLE IF EXISTS rca.reports;
DROP SCHEMA IF EXISTS rca;
