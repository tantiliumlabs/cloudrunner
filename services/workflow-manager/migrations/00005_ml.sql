-- +goose Up
-- +goose StatementBegin

-- ML pipelines share data_pipelines (versions, schedules, triggers, Git,
-- notifications); type tells them apart. Names stay unique per tenant
-- across both types -- every Argo object name is derived from them.
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS type VARCHAR(10) NOT NULL DEFAULT 'data';
CREATE INDEX IF NOT EXISTS data_pipelines_tenant_type_idx ON data_pipelines (tenant_id, type);

-- The model registry: one row per named model, one immutable row per
-- registered version (files under s3://<bucket>/models/<tenant>/<model>/vN/).
CREATE TABLE IF NOT EXISTS ml_models (
    id                 UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          VARCHAR(128) NOT NULL,
    name               VARCHAR(63)  NOT NULL,
    framework          VARCHAR(20)  NOT NULL,
    task               VARCHAR(100) NOT NULL DEFAULT '',
    latest_version     INT          NOT NULL DEFAULT 0,
    production_version INT,
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT ml_models_name_uniq UNIQUE (tenant_id, name)
);

CREATE TABLE IF NOT EXISTS ml_model_versions (
    id          UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
    model_id    UUID         NOT NULL REFERENCES ml_models (id) ON DELETE CASCADE,
    tenant_id   VARCHAR(128) NOT NULL,
    version     INT          NOT NULL,
    status      VARCHAR(20)  NOT NULL,
    uri         TEXT         NOT NULL,
    scorecard   JSONB        NOT NULL DEFAULT '{}',
    gate_result JSONB,
    lineage     JSONB        NOT NULL DEFAULT '{}',
    run_uid     VARCHAR(64)  NOT NULL,
    created_by  VARCHAR(255) NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT ml_model_versions_uniq UNIQUE (model_id, version),
    -- One version per run: a replayed register stage finds its own row.
    CONSTRAINT ml_model_versions_run_uniq UNIQUE (model_id, run_uid)
);

-- A model's InferenceService per environment (staging, production).
CREATE TABLE IF NOT EXISTS ml_deployments (
    id             UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
    model_id       UUID         NOT NULL REFERENCES ml_models (id) ON DELETE CASCADE,
    tenant_id      VARCHAR(128) NOT NULL,
    env            VARCHAR(20)  NOT NULL,
    namespace      VARCHAR(63)  NOT NULL,
    service        VARCHAR(63)  NOT NULL,
    version        INT,
    canary_version INT,
    canary_percent INT          NOT NULL DEFAULT 0,
    status         VARCHAR(20)  NOT NULL,
    message        TEXT         NOT NULL DEFAULT '',
    host           VARCHAR(255) NOT NULL DEFAULT '',
    token_hash     VARCHAR(64)  NOT NULL DEFAULT '',
    run_uid        VARCHAR(64)  NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT ml_deployments_env_uniq UNIQUE (model_id, env)
);
CREATE INDEX IF NOT EXISTS ml_deployments_token_idx ON ml_deployments (token_hash);

-- Control stages the ML stage controller handled, one row per (run, stage).
CREATE TABLE IF NOT EXISTS ml_stage_actions (
    run_uid    VARCHAR(64)  NOT NULL,
    stage      VARCHAR(40)  NOT NULL,
    result     VARCHAR(20)  NOT NULL,
    detail     TEXT         NOT NULL DEFAULT '',
    outputs    JSONB,
    state      JSONB,
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_uid, stage)
);

-- Argo's status.resourcesDuration: resource-seconds a run used per
-- resource (cpu, memory in 100Mi units, nvidia.com/gpu) -- priced into a
-- cost estimate at read time.
ALTER TABLE workflow_runs ADD COLUMN IF NOT EXISTS resources_duration JSONB;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE workflow_runs DROP COLUMN IF EXISTS resources_duration;
DROP TABLE IF EXISTS ml_stage_actions;
DROP TABLE IF EXISTS ml_deployments;
DROP TABLE IF EXISTS ml_model_versions;
DROP TABLE IF EXISTS ml_models;
DROP INDEX IF EXISTS data_pipelines_tenant_type_idx;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS type;
-- +goose StatementEnd
