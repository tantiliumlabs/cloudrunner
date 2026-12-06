-- +goose Up
-- Disk each app has in each metering window, in GB x seconds, stored as usage
-- like CPU and memory. disk_secs is how long in that window it had any, so the
-- spend route can tell a size from a total when applying the included allowance.
ALTER TABLE app_usage_samples
    ADD COLUMN IF NOT EXISTS disk_gb_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS disk_secs INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE app_usage_samples
    DROP COLUMN IF EXISTS disk_gb_seconds,
    DROP COLUMN IF EXISTS disk_secs;
