-- +goose Up
-- One row per app per minute: did it answer at its address? Only apps meant to
-- be serving are checked, so paused or stopped time never counts as downtime.
CREATE TABLE IF NOT EXISTS app_uptime_samples (
    app_id TEXT NOT NULL,
    minute TIMESTAMPTZ NOT NULL,
    tenant_id TEXT NOT NULL,
    cloud_space_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    up BOOLEAN NOT NULL,
    PRIMARY KEY (app_id, minute)
);
CREATE INDEX IF NOT EXISTS app_uptime_samples_space_minute
    ON app_uptime_samples (tenant_id, cloud_space_id, minute);

-- +goose Down
DROP TABLE IF EXISTS app_uptime_samples;
