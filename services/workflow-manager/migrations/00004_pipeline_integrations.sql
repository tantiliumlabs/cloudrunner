-- +goose Up
-- +goose StatementBegin

-- Event triggers (Argo Events), run notifications (Slack / PagerDuty) and
-- Git-sourced definitions: pipeline settings, not versioned.
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS triggers      JSONB NOT NULL DEFAULT '[]';
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS notifications JSONB NOT NULL DEFAULT '[]';
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS source        VARCHAR(10) NOT NULL DEFAULT 'ui';
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS git           JSONB;
ALTER TABLE data_pipelines ADD COLUMN IF NOT EXISTS git_status    JSONB;

-- What revision of the namespace provisioning spec a tenant namespace was
-- last reconciled to; a newer one re-provisions it on next use.
ALTER TABLE tenant_data_namespaces ADD COLUMN IF NOT EXISTS spec_version INT NOT NULL DEFAULT 1;

-- One row per (run, channel) a notification was sent for: the watcher sees
-- a finished run again on every resync and restart, this makes sure each
-- channel hears about it once.
CREATE TABLE IF NOT EXISTS workflow_notifications (
    run_uid    VARCHAR(64)  NOT NULL,
    channel    VARCHAR(80)  NOT NULL,
    result     VARCHAR(10)  NOT NULL DEFAULT 'pending',
    detail     TEXT         NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_uid, channel)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS workflow_notifications;
ALTER TABLE tenant_data_namespaces DROP COLUMN IF EXISTS spec_version;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS git_status;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS git;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS source;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS notifications;
ALTER TABLE data_pipelines DROP COLUMN IF EXISTS triggers;
-- +goose StatementEnd
