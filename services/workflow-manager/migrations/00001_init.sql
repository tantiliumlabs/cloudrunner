-- +goose Up
-- +goose StatementBegin

-- Watched clusters and what probing them for Argo found.
CREATE TABLE IF NOT EXISTS workflow_clusters (
    cluster_id      VARCHAR(255) PRIMARY KEY,
    name            VARCHAR(255) NOT NULL DEFAULT '',
    provider        VARCHAR(50)  NOT NULL DEFAULT '',
    region          VARCHAR(100) NOT NULL DEFAULT '',
    is_host         BOOLEAN      NOT NULL DEFAULT FALSE,
    argo_detected   BOOLEAN      NOT NULL DEFAULT FALSE,
    argo_server_ref VARCHAR(512) NOT NULL DEFAULT '',
    watching        BOOLEAN      NOT NULL DEFAULT FALSE,
    error           TEXT         NOT NULL DEFAULT '',
    last_synced_at  TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- One row per Argo Workflow on any watched cluster, rewritten by the
-- watcher on every change. Live clusters are the source of truth while a
-- run is in progress; once Argo garbage-collects the Workflow the row is
-- its history (deleted_from_cluster_at set).
CREATE TABLE IF NOT EXISTS workflow_runs (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cluster_id              VARCHAR(255) NOT NULL,
    region                  VARCHAR(100) NOT NULL DEFAULT '',
    provider                VARCHAR(50)  NOT NULL DEFAULT '',
    namespace               VARCHAR(253) NOT NULL,
    name                    VARCHAR(253) NOT NULL,
    uid                     VARCHAR(64)  NOT NULL DEFAULT '',
    -- NULL for runs no tenant owns (other clusters, non-KubeOpera
    -- namespaces): those are visible to super_admins and grant holders only.
    tenant_id               VARCHAR(255),
    source                  VARCHAR(20)  NOT NULL DEFAULT 'external',
    data_pipeline_id        UUID,
    data_pipeline_version   INT,
    template_ref            VARCHAR(253) NOT NULL DEFAULT '',
    cron_workflow           VARCHAR(253) NOT NULL DEFAULT '',
    phase                   VARCHAR(20)  NOT NULL DEFAULT 'Pending',
    message                 TEXT         NOT NULL DEFAULT '',
    progress                VARCHAR(32)  NOT NULL DEFAULT '',
    shutdown                VARCHAR(20)  NOT NULL DEFAULT '',
    started_at              TIMESTAMPTZ,
    finished_at             TIMESTAMPTZ,
    parameters              JSONB,
    labels                  JSONB,
    dag_snapshot            JSONB,
    deleted_from_cluster_at TIMESTAMPTZ,
    created_at              TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT workflow_runs_key UNIQUE (cluster_id, namespace, name)
);
CREATE INDEX IF NOT EXISTS workflow_runs_tenant_started_idx ON workflow_runs (tenant_id, started_at DESC);
CREATE INDEX IF NOT EXISTS workflow_runs_started_idx ON workflow_runs (started_at DESC);
CREATE INDEX IF NOT EXISTS workflow_runs_cluster_phase_idx ON workflow_runs (cluster_id, phase);
CREATE INDEX IF NOT EXISTS workflow_runs_template_idx ON workflow_runs (template_ref);
CREATE INDEX IF NOT EXISTS workflow_runs_pipeline_idx ON workflow_runs (data_pipeline_id, started_at DESC);

-- Audit trail of every retry/stop/terminate/submit/run.
CREATE TABLE IF NOT EXISTS workflow_actions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cluster_id    VARCHAR(255) NOT NULL,
    namespace     VARCHAR(253) NOT NULL,
    name          VARCHAR(253) NOT NULL,
    action        VARCHAR(20)  NOT NULL,
    tenant_id     VARCHAR(255) NOT NULL DEFAULT '',
    actor_user_id VARCHAR(255) NOT NULL DEFAULT '',
    actor_email   VARCHAR(320) NOT NULL DEFAULT '',
    result        VARCHAR(10)  NOT NULL,
    detail        TEXT         NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS workflow_actions_run_idx ON workflow_actions (cluster_id, namespace, name, created_at DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS workflow_actions;
DROP TABLE IF EXISTS workflow_runs;
DROP TABLE IF EXISTS workflow_clusters;
-- +goose StatementEnd
