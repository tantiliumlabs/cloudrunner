-- +goose Up
-- What each app reserved (CPU and memory requests) in each metering window,
-- so a cloudspace's spend this month is measured rather than estimated.
-- Usage is stored, not money: the spend route prices it with the same rates
-- and method as the new-app wizard's quotes. app_id '' is the vCluster's own
-- pods (the environment itself, DNS, GitOps agents), shown as shared.
-- Written by the cost meter (COST_METERING=on); no existing table changes.
CREATE TABLE IF NOT EXISTS app_usage_samples (
    cloud_space_id   VARCHAR(255)     NOT NULL,
    tenant_id        VARCHAR(255)     NOT NULL DEFAULT '',
    host_namespace   VARCHAR(255)     NOT NULL,
    app_id           VARCHAR(255)     NOT NULL DEFAULT '',
    app_name         VARCHAR(255)     NOT NULL DEFAULT '',
    period_start     TIMESTAMPTZ      NOT NULL,
    period_secs      INTEGER          NOT NULL,
    cpu_core_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    mem_gb_seconds   DOUBLE PRECISION NOT NULL DEFAULT 0,
    pods             INTEGER          NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ      NOT NULL DEFAULT now(),
    -- One row per window: a second replica metering the same window is a
    -- no-op, never a double count.
    PRIMARY KEY (host_namespace, app_id, period_start)
);

CREATE INDEX IF NOT EXISTS idx_app_usage_samples_tenant_space_time
    ON app_usage_samples (tenant_id, cloud_space_id, period_start);

-- +goose Down
DROP INDEX IF EXISTS idx_app_usage_samples_tenant_space_time;
DROP TABLE IF EXISTS app_usage_samples;
