-- +goose Up
CREATE SCHEMA IF NOT EXISTS analysis;

SET search_path TO analysis;

CREATE TABLE IF NOT EXISTS analysis_results (
    id           TEXT        PRIMARY KEY,
    cluster_id   TEXT        NOT NULL,
    timestamp    TIMESTAMPTZ NOT NULL,
    health_score DOUBLE PRECISION NOT NULL DEFAULT 0,
    risk_score   DOUBLE PRECISION NOT NULL DEFAULT 0,
    anomalies    JSONB       NOT NULL DEFAULT '[]',
    decisions    JSONB       NOT NULL DEFAULT '[]',
    summary      TEXT        NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_analysis_results_cluster_ts ON analysis_results (cluster_id, timestamp DESC);

CREATE TABLE IF NOT EXISTS feedback_signals (
    id          TEXT        PRIMARY KEY,
    cluster_id  TEXT        NOT NULL,
    metric      TEXT        NOT NULL,
    signal      TEXT        NOT NULL,
    magnitude   DOUBLE PRECISION NOT NULL DEFAULT 0,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_feedback_signals_cluster ON feedback_signals (cluster_id, received_at DESC);

-- +goose Down
DROP SCHEMA IF EXISTS analysis CASCADE;
