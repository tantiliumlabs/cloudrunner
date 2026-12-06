-- +goose Up
-- Background services: what an app runs as (web, worker, cron, job,
-- job-on-deploy) and its run settings. Every existing app is web, so the
-- defaults leave them exactly as they were.
ALTER TABLE apps
    ADD COLUMN IF NOT EXISTS kind VARCHAR(32) NOT NULL DEFAULT 'web',
    ADD COLUMN IF NOT EXISTS workload JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE INDEX IF NOT EXISTS idx_apps_kind ON apps(kind);

-- +goose Down
DROP INDEX IF EXISTS idx_apps_kind;
ALTER TABLE apps
    DROP COLUMN IF EXISTS kind,
    DROP COLUMN IF EXISTS workload;
