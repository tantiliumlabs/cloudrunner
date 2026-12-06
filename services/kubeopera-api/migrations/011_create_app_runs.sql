-- +goose Up
-- One row per run of a job, kept after Kubernetes cleans up the Job and its
-- pods, so history outlives them. id is the Job's UID. A row with finished_at
-- set never changes again.
CREATE TABLE IF NOT EXISTS app_runs (
    id             VARCHAR(36)  PRIMARY KEY,
    app_id         VARCHAR(255) NOT NULL,
    tenant_id      VARCHAR(255) NOT NULL DEFAULT '',
    job_name       VARCHAR(255) NOT NULL,
    trigger_kind   VARCHAR(16)  NOT NULL,
    triggered_by   VARCHAR(255) NOT NULL DEFAULT '',
    status         VARCHAR(16)  NOT NULL,
    started_at     TIMESTAMPTZ  NOT NULL,
    finished_at    TIMESTAMPTZ,
    duration_ms    BIGINT,
    exit_code      INTEGER,
    reason         VARCHAR(64)  NOT NULL DEFAULT '',
    attempts       INTEGER      NOT NULL DEFAULT 0,
    revision       TEXT         NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_app_runs_app_started ON app_runs (app_id, started_at DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_app_runs_app_started;
DROP TABLE IF EXISTS app_runs;
