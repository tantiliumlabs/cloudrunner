-- +goose Up
-- +goose StatementBegin

-- engine=argo pipelines: KubeOpera itself executes the run on Argo Workflows
-- (via build-service) instead of only recording a tenant's external CI.
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS engine VARCHAR(20) NOT NULL DEFAULT 'external';
-- Branches whose pushes trigger a run; empty = just `branch`.
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS branches TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS dockerfile_path VARCHAR(512) NOT NULL DEFAULT 'Dockerfile';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS build_context VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS test_image VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS test_command TEXT NOT NULL DEFAULT '';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS scan_severity VARCHAR(100) NOT NULL DEFAULT 'CRITICAL,HIGH';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS scan_ignore_unfixed BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS sign_image BOOLEAN NOT NULL DEFAULT FALSE;
-- Per-pipeline webhook secret, AES-GCM encrypted (WEBHOOK_SECRET_KEY) --
-- encrypted rather than hashed because verifying an HMAC needs the
-- plaintext. Replaces the single platform-wide GITHUB_WEBHOOK_SECRET for
-- argo pipelines, which would let any tenant forge pushes for another
-- tenant's repository.
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS webhook_secret_enc BYTEA;

-- Ordered promotion targets of an argo pipeline: each an existing app in
-- one of the tenant's vClusters. Position 0 deploys automatically; any
-- environment with requires_approval waits for a human first.
CREATE TABLE IF NOT EXISTS pipeline_environments (
    id                     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_id            UUID NOT NULL REFERENCES pipelines(id) ON DELETE CASCADE,
    position               INT NOT NULL,
    name                   VARCHAR(63) NOT NULL,
    cloud_space_id         VARCHAR(255) NOT NULL,
    tenant_cr_name         VARCHAR(255) NOT NULL DEFAULT '',
    app_id                 VARCHAR(255) NOT NULL,
    app_name               VARCHAR(255) NOT NULL DEFAULT '',
    namespace              VARCHAR(255) NOT NULL DEFAULT '',
    requires_approval      BOOLEAN NOT NULL DEFAULT FALSE,
    approver_user_ids      TEXT[] NOT NULL DEFAULT '{}',
    approval_timeout_hours INT NOT NULL DEFAULT 72,
    CONSTRAINT pipeline_environments_position_uniq UNIQUE (pipeline_id, position),
    CONSTRAINT pipeline_environments_name_uniq UNIQUE (pipeline_id, name)
);

ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS workflow_name VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS image_ref VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS image_digest VARCHAR(100) NOT NULL DEFAULT '';
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS triggered_by VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS status_reason TEXT NOT NULL DEFAULT '';

-- kind: build | scan | sign | approval | deploy (empty for external CI
-- stages); environment names the pipeline environment an approval/deploy
-- stage belongs to; position orders stages for display.
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS position INT NOT NULL DEFAULT 0;
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS kind VARCHAR(20) NOT NULL DEFAULT '';
ALTER TABLE stage_runs ADD COLUMN IF NOT EXISTS environment VARCHAR(63) NOT NULL DEFAULT '';

-- Append-only audit of every approval-gate decision.
CREATE TABLE IF NOT EXISTS stage_approvals (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_run_id UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    environment     VARCHAR(63) NOT NULL,
    decision        VARCHAR(20) NOT NULL,
    actor_user_id   VARCHAR(255) NOT NULL DEFAULT '',
    actor_email     VARCHAR(255) NOT NULL DEFAULT '',
    comment         TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_stage_approvals_run ON stage_approvals (pipeline_run_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS stage_approvals;
ALTER TABLE stage_runs DROP COLUMN IF EXISTS environment;
ALTER TABLE stage_runs DROP COLUMN IF EXISTS kind;
ALTER TABLE stage_runs DROP COLUMN IF EXISTS position;
ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS status_reason;
ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS triggered_by;
ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS image_digest;
ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS image_ref;
ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS workflow_name;
DROP TABLE IF EXISTS pipeline_environments;
ALTER TABLE pipelines DROP COLUMN IF EXISTS webhook_secret_enc;
ALTER TABLE pipelines DROP COLUMN IF EXISTS sign_image;
ALTER TABLE pipelines DROP COLUMN IF EXISTS scan_ignore_unfixed;
ALTER TABLE pipelines DROP COLUMN IF EXISTS scan_severity;
ALTER TABLE pipelines DROP COLUMN IF EXISTS test_command;
ALTER TABLE pipelines DROP COLUMN IF EXISTS test_image;
ALTER TABLE pipelines DROP COLUMN IF EXISTS build_context;
ALTER TABLE pipelines DROP COLUMN IF EXISTS dockerfile_path;
ALTER TABLE pipelines DROP COLUMN IF EXISTS branches;
ALTER TABLE pipelines DROP COLUMN IF EXISTS engine;
-- +goose StatementEnd
