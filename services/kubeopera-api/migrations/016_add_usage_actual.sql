-- +goose Up
-- What the pods actually used in each metering window, from metrics-server, next
-- to what they reserved. NULL means it wasn't measured (windows from before this
-- column, or metrics-server unavailable), which is different from zero.
ALTER TABLE app_usage_samples
    ADD COLUMN IF NOT EXISTS cpu_used_core_seconds DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS mem_used_gb_seconds DOUBLE PRECISION;

-- +goose Down
ALTER TABLE app_usage_samples
    DROP COLUMN IF EXISTS cpu_used_core_seconds,
    DROP COLUMN IF EXISTS mem_used_gb_seconds;
