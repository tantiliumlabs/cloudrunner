-- +goose Up
-- +goose StatementBegin

-- One row per engine=argo pipeline run this service executes on Argo
-- Workflows. `spec` is the run's frozen definition (commit, image, ordered
-- environments with their app/vCluster) as cicd-gateway sent it at start --
-- deploy callbacks resolve their target from here, never from anything the
-- workflow pod sends, and a pipeline edited mid-run can't change a run
-- already in flight.
CREATE TABLE IF NOT EXISTS pipeline_executions (
    run_id             VARCHAR(255) PRIMARY KEY,
    pipeline_id        VARCHAR(255) NOT NULL,
    tenant_id          VARCHAR(255) NOT NULL,
    workflow_name      VARCHAR(255) NOT NULL DEFAULT '',
    image_repo         VARCHAR(512) NOT NULL,
    image_tag          VARCHAR(255) NOT NULL,
    image_digest       VARCHAR(100) NOT NULL DEFAULT '',
    spec               JSONB NOT NULL,
    -- sha256 of the run's callback token (the plaintext only ever lives in
    -- the ci-run-<run_id> Secret mounted into the deploy step).
    run_token_hash     VARCHAR(64) NOT NULL,
    -- CR generation each environment's image change landed at, keyed by
    -- environment position -- what the rollout check compares against.
    deploy_generations JSONB NOT NULL DEFAULT '{}',
    status             VARCHAR(50) NOT NULL DEFAULT 'queued',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_pipeline_executions_tenant ON pipeline_executions (tenant_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS pipeline_executions;
-- +goose StatementEnd
