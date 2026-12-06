-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS pipelines (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    cluster_id     VARCHAR(255) NOT NULL,
    name           VARCHAR(255) NOT NULL,
    repository     TEXT         NOT NULL,
    branch         VARCHAR(255) NOT NULL DEFAULT 'main',
    provider       VARCHAR(50)  NOT NULL DEFAULT 'github',
    trigger_events TEXT[]       NOT NULL DEFAULT '{}',
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS pipeline_runs (
    id            UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_id   UUID         REFERENCES pipelines(id) ON DELETE CASCADE,
    cluster_id    VARCHAR(255) NOT NULL,
    status        VARCHAR(50)  NOT NULL DEFAULT 'queued',
    trigger_type  VARCHAR(50)  NOT NULL DEFAULT 'push',
    commit        VARCHAR(255) NOT NULL DEFAULT '',
    branch        VARCHAR(255) NOT NULL DEFAULT '',
    author        VARCHAR(255),
    message       TEXT,
    started_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    finished_at   TIMESTAMPTZ,
    duration_secs INT,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS stage_runs (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_run_id UUID        NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    name            VARCHAR(255) NOT NULL,
    status          VARCHAR(50)  NOT NULL DEFAULT 'queued',
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ,
    log_url         TEXT
);

CREATE INDEX IF NOT EXISTS idx_pipeline_runs_pipeline  ON pipeline_runs (pipeline_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_cluster   ON pipeline_runs (cluster_id,  started_at DESC);
CREATE INDEX IF NOT EXISTS idx_stage_runs_run          ON stage_runs (pipeline_run_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS stage_runs;
DROP TABLE IF EXISTS pipeline_runs;
DROP TABLE IF EXISTS pipelines;
-- +goose StatementEnd
