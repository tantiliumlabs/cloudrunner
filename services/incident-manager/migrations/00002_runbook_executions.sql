-- +goose Up
CREATE TABLE IF NOT EXISTS incidents.runbook_executions (
    id           TEXT PRIMARY KEY,
    incident_id  TEXT NOT NULL REFERENCES incidents.incidents(id) ON DELETE CASCADE,
    runbook_id   TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'pending',
    step_results JSONB NOT NULL DEFAULT '[]',
    started_by   TEXT NOT NULL DEFAULT 'system',
    error        TEXT NOT NULL DEFAULT '',
    started_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at  TIMESTAMPTZ
);
CREATE INDEX idx_runbook_executions_incident ON incidents.runbook_executions(incident_id);

CREATE TABLE IF NOT EXISTS incidents.post_incident_reports (
    id           TEXT PRIMARY KEY,
    incident_id  TEXT NOT NULL REFERENCES incidents.incidents(id) ON DELETE CASCADE,
    summary      TEXT NOT NULL DEFAULT '',
    root_cause   TEXT NOT NULL DEFAULT '',
    impact       TEXT NOT NULL DEFAULT '',
    action_items JSONB NOT NULL DEFAULT '[]',
    generated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX idx_pir_incident ON incidents.post_incident_reports(incident_id);

-- +goose Down
DROP TABLE IF EXISTS incidents.post_incident_reports;
DROP TABLE IF EXISTS incidents.runbook_executions;
