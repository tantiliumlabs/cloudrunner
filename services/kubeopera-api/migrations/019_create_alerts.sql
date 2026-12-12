-- +goose Up
-- Tenant alert rules: one per kind for a cloudspace (app_id '' covers every
-- app) and one per kind for a single app, which replaces the cloudspace's.
CREATE TABLE IF NOT EXISTS alert_rules (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    cloud_space_id TEXT NOT NULL,
    app_id TEXT NOT NULL DEFAULT '',
    app_name TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL CHECK (kind IN ('app_down', 'error_rate', 'latency_p95', 'cpu', 'memory', 'restarts')),
    threshold DOUBLE PRECISION NOT NULL DEFAULT 0,
    window_minutes INTEGER NOT NULL CHECK (window_minutes BETWEEN 1 AND 60),
    severity TEXT NOT NULL CHECK (severity IN ('warning', 'critical')),
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (cloud_space_id, app_id, kind)
);

-- Cloudspaces that have been given the default rules, so deleting one sticks.
CREATE TABLE IF NOT EXISTS alert_defaults (
    cloud_space_id TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Where alerts go. target is what may be shown; a Slack or webhook URL and
-- the signing secret are only in sealed, encrypted.
CREATE TABLE IF NOT EXISTS alert_channels (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    cloud_space_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('email', 'slack', 'webhook')),
    name TEXT NOT NULL,
    target TEXT NOT NULL,
    sealed BYTEA,
    critical_only BOOLEAN NOT NULL DEFAULT false,
    enabled BOOLEAN NOT NULL DEFAULT true,
    last_sent_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    last_test_at TIMESTAMPTZ,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS alert_channels_space ON alert_channels (tenant_id, cloud_space_id);

-- One row per time a rule fired. It copies the rule, so history survives the
-- rule's deletion.
CREATE TABLE IF NOT EXISTS alert_events (
    id TEXT PRIMARY KEY,
    rule_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL,
    cloud_space_id TEXT NOT NULL,
    app_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    kind TEXT NOT NULL,
    severity TEXT NOT NULL,
    threshold DOUBLE PRECISION NOT NULL,
    value DOUBLE PRECISION NOT NULL,
    window_minutes INTEGER NOT NULL,
    summary TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    ok_since TIMESTAMPTZ,
    resolved_at TIMESTAMPTZ
);
-- At most one open alert per rule and app, whatever the number of replicas.
CREATE UNIQUE INDEX IF NOT EXISTS alert_events_open ON alert_events (rule_id, app_id) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS alert_events_space ON alert_events (tenant_id, cloud_space_id, started_at DESC);

-- Messages to send, written with the event so a restart loses none.
CREATE TABLE IF NOT EXISTS alert_deliveries (
    event_id TEXT NOT NULL REFERENCES alert_events (id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES alert_channels (id) ON DELETE CASCADE,
    type TEXT NOT NULL CHECK (type IN ('firing', 'resolved')),
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL,
    next_at TIMESTAMPTZ NOT NULL,
    done_at TIMESTAMPTZ,
    PRIMARY KEY (event_id, channel_id, type)
);
CREATE INDEX IF NOT EXISTS alert_deliveries_due ON alert_deliveries (next_at) WHERE done_at IS NULL;

-- +goose Down
DROP TABLE IF EXISTS alert_deliveries;
DROP TABLE IF EXISTS alert_events;
DROP TABLE IF EXISTS alert_channels;
DROP TABLE IF EXISTS alert_defaults;
DROP TABLE IF EXISTS alert_rules;
