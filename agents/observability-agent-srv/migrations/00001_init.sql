-- +goose Up
CREATE SCHEMA IF NOT EXISTS observability;

SET search_path TO observability;

CREATE TABLE IF NOT EXISTS telemetry_snapshots (
    id                     TEXT        PRIMARY KEY,
    cluster_id             TEXT        NOT NULL,
    source                 TEXT        NOT NULL,
    timestamp              TIMESTAMPTZ NOT NULL,
    cpu_usage_pct          DOUBLE PRECISION NOT NULL DEFAULT 0,
    memory_usage_pct       DOUBLE PRECISION NOT NULL DEFAULT 0,
    pod_count              INTEGER     NOT NULL DEFAULT 0,
    failed_pod_count       INTEGER     NOT NULL DEFAULT 0,
    node_count             INTEGER     NOT NULL DEFAULT 0,
    ready_node_count       INTEGER     NOT NULL DEFAULT 0,
    crash_loop_count       INTEGER     NOT NULL DEFAULT 0,
    api_server_latency_ms  DOUBLE PRECISION NOT NULL DEFAULT 0,
    network_rx_bytes_ps    DOUBLE PRECISION NOT NULL DEFAULT 0,
    network_tx_bytes_ps    DOUBLE PRECISION NOT NULL DEFAULT 0,
    health_score           DOUBLE PRECISION NOT NULL DEFAULT 0,
    security_score         DOUBLE PRECISION NOT NULL DEFAULT 0,
    pipeline_success_rate  DOUBLE PRECISION NOT NULL DEFAULT 0,
    active_incidents       INTEGER     NOT NULL DEFAULT 0,
    estimated_cost_usd_hr  DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_telemetry_cluster_ts ON telemetry_snapshots (cluster_id, timestamp DESC);

CREATE TABLE IF NOT EXISTS log_entries (
    id          TEXT        PRIMARY KEY,
    cluster_id  TEXT        NOT NULL,
    namespace   TEXT        NOT NULL DEFAULT '',
    pod_name    TEXT        NOT NULL DEFAULT '',
    container   TEXT        NOT NULL DEFAULT '',
    level       TEXT        NOT NULL DEFAULT 'info',
    message     TEXT        NOT NULL,
    timestamp   TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_log_entries_cluster ON log_entries (cluster_id, timestamp DESC);

CREATE TABLE IF NOT EXISTS cluster_events (
    id          TEXT        PRIMARY KEY,
    cluster_id  TEXT        NOT NULL,
    namespace   TEXT        NOT NULL DEFAULT '',
    kind        TEXT        NOT NULL DEFAULT '',
    name        TEXT        NOT NULL DEFAULT '',
    reason      TEXT        NOT NULL DEFAULT '',
    message     TEXT        NOT NULL DEFAULT '',
    count       INTEGER     NOT NULL DEFAULT 1,
    first_seen  TIMESTAMPTZ NOT NULL,
    last_seen   TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_cluster_events_cluster ON cluster_events (cluster_id, last_seen DESC);

-- +goose Down
DROP SCHEMA IF EXISTS observability CASCADE;
