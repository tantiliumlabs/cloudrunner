-- +goose Up
CREATE SCHEMA IF NOT EXISTS anomaly;

CREATE TABLE IF NOT EXISTS anomaly.anomaly_events (
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL,
    metric       TEXT NOT NULL,
    value        DOUBLE PRECISION NOT NULL DEFAULT 0,
    z_score      DOUBLE PRECISION NOT NULL DEFAULT 0,
    baseline     DOUBLE PRECISION NOT NULL DEFAULT 0,
    severity     TEXT NOT NULL DEFAULT 'low',
    namespace    TEXT NOT NULL DEFAULT '',
    resource     TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    acknowledged BOOLEAN NOT NULL DEFAULT FALSE,
    healing_id   TEXT NOT NULL DEFAULT '',
    detected_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_anomaly_events_cluster_id   ON anomaly.anomaly_events (cluster_id);
CREATE INDEX IF NOT EXISTS idx_anomaly_events_severity     ON anomaly.anomaly_events (severity);
CREATE INDEX IF NOT EXISTS idx_anomaly_events_detected_at  ON anomaly.anomaly_events (detected_at DESC);

CREATE TABLE IF NOT EXISTS anomaly.alert_rules (
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL,
    name         TEXT NOT NULL,
    metric       TEXT NOT NULL,
    condition    TEXT NOT NULL DEFAULT 'gt',
    threshold    DOUBLE PRECISION NOT NULL DEFAULT 0,
    severity     TEXT NOT NULL DEFAULT 'medium',
    action       TEXT NOT NULL DEFAULT 'notify',
    auto_execute BOOLEAN NOT NULL DEFAULT FALSE,
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS anomaly.remediation_logs (
    id           TEXT PRIMARY KEY,
    anomaly_id   TEXT NOT NULL,
    cluster_id   TEXT NOT NULL,
    action_type  TEXT NOT NULL,
    target_kind  TEXT NOT NULL DEFAULT '',
    target_name  TEXT NOT NULL DEFAULT '',
    namespace    TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'pending',
    error_msg    TEXT NOT NULL DEFAULT '',
    executed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_remediation_logs_cluster_id  ON anomaly.remediation_logs (cluster_id);
CREATE INDEX IF NOT EXISTS idx_remediation_logs_executed_at ON anomaly.remediation_logs (executed_at DESC);

-- +goose Down
DROP TABLE IF EXISTS anomaly.remediation_logs;
DROP TABLE IF EXISTS anomaly.alert_rules;
DROP TABLE IF EXISTS anomaly.anomaly_events;
DROP SCHEMA IF EXISTS anomaly;
