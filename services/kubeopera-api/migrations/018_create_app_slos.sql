-- +goose Up
-- Tenant SLOs: one per kind per app. Targets are a fraction (0.995), the
-- window is in days, and latency SLOs carry a threshold that matches an
-- ingress-nginx histogram bucket.
CREATE TABLE IF NOT EXISTS app_slos (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    cloud_space_id TEXT NOT NULL,
    app_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('availability', 'latency')),
    target DOUBLE PRECISION NOT NULL CHECK (target > 0 AND target < 1),
    window_days INTEGER NOT NULL DEFAULT 30 CHECK (window_days IN (7, 28, 30)),
    latency_threshold_ms INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL DEFAULT 'auto' CHECK (source IN ('auto', 'requests', 'uptime')),
    notify_email TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (app_id, kind)
);
CREATE INDEX IF NOT EXISTS app_slos_space ON app_slos (tenant_id, cloud_space_id);

-- Good and total events per SLO per hour. Counts, not ratios, so any window
-- adds up exactly; an hour with no traffic and no checks has no row (a gap).
CREATE TABLE IF NOT EXISTS app_slo_samples (
    slo_id TEXT NOT NULL REFERENCES app_slos (id) ON DELETE CASCADE,
    hour TIMESTAMPTZ NOT NULL,
    good DOUBLE PRECISION NOT NULL,
    total DOUBLE PRECISION NOT NULL,
    source TEXT NOT NULL,
    PRIMARY KEY (slo_id, hour)
);

-- Apps that have been given their default SLOs, so deleting one isn't undone.
CREATE TABLE IF NOT EXISTS app_slo_defaults (
    app_id TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One row per burn alert sent, keyed by period so a long burn alerts once
-- per period and severity, whatever the number of replicas.
CREATE TABLE IF NOT EXISTS slo_alerts_sent (
    slo_id TEXT NOT NULL REFERENCES app_slos (id) ON DELETE CASCADE,
    severity TEXT NOT NULL,
    period_start TIMESTAMPTZ NOT NULL,
    sent_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (slo_id, severity, period_start)
);

-- +goose Down
DROP TABLE IF EXISTS slo_alerts_sent;
DROP TABLE IF EXISTS app_slo_defaults;
DROP TABLE IF EXISTS app_slo_samples;
DROP TABLE IF EXISTS app_slos;
