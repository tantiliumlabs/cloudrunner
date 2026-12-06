-- +goose Up
CREATE SCHEMA IF NOT EXISTS predictor;

CREATE TABLE IF NOT EXISTS predictor.metric_series (
    id         TEXT PRIMARY KEY,
    cluster_id TEXT NOT NULL,
    namespace  TEXT NOT NULL DEFAULT '',
    workload   TEXT NOT NULL DEFAULT '',
    metric     TEXT NOT NULL,
    value      DOUBLE PRECISION NOT NULL DEFAULT 0,
    timestamp  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_metric_series_lookup    ON predictor.metric_series (cluster_id, namespace, workload, metric);
CREATE INDEX IF NOT EXISTS idx_metric_series_timestamp ON predictor.metric_series (timestamp DESC);

CREATE TABLE IF NOT EXISTS predictor.forecasts (
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL,
    namespace    TEXT NOT NULL DEFAULT '',
    workload     TEXT NOT NULL DEFAULT '',
    metric       TEXT NOT NULL,
    algorithm    TEXT NOT NULL DEFAULT 'holt_winters',
    points       JSONB NOT NULL DEFAULT '[]',
    confidence   DOUBLE PRECISION NOT NULL DEFAULT 0,
    horizon_mins INT NOT NULL DEFAULT 60,
    generated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_forecasts_lookup      ON predictor.forecasts (cluster_id, namespace, workload);
CREATE INDEX IF NOT EXISTS idx_forecasts_generated   ON predictor.forecasts (generated_at DESC);

CREATE TABLE IF NOT EXISTS predictor.scaling_decisions (
    id                 TEXT PRIMARY KEY,
    forecast_id        TEXT NOT NULL DEFAULT '',
    cluster_id         TEXT NOT NULL,
    namespace          TEXT NOT NULL DEFAULT '',
    workload           TEXT NOT NULL DEFAULT '',
    current_replicas   INT NOT NULL DEFAULT 1,
    recommend_replicas INT NOT NULL DEFAULT 1,
    reason             TEXT NOT NULL DEFAULT '',
    confidence         DOUBLE PRECISION NOT NULL DEFAULT 0,
    status             TEXT NOT NULL DEFAULT 'pending',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    executed_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_scaling_decisions_cluster ON predictor.scaling_decisions (cluster_id);
CREATE INDEX IF NOT EXISTS idx_scaling_decisions_status  ON predictor.scaling_decisions (status);

-- +goose Down
DROP TABLE IF EXISTS predictor.scaling_decisions;
DROP TABLE IF EXISTS predictor.forecasts;
DROP TABLE IF EXISTS predictor.metric_series;
DROP SCHEMA IF EXISTS predictor;
