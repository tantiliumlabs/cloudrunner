-- +goose Up
CREATE SCHEMA IF NOT EXISTS action;

SET search_path TO action;

CREATE TABLE IF NOT EXISTS action_requests (
    id           TEXT        PRIMARY KEY,
    cluster_id   TEXT        NOT NULL,
    result_id    TEXT        NOT NULL,
    decision_id  TEXT        NOT NULL,
    action_type  TEXT        NOT NULL,
    target_kind  TEXT        NOT NULL DEFAULT '',
    target_name  TEXT        NOT NULL DEFAULT '',
    namespace    TEXT        NOT NULL DEFAULT '',
    reason       TEXT        NOT NULL DEFAULT '',
    confidence   DOUBLE PRECISION NOT NULL DEFAULT 0,
    auto_approve BOOLEAN     NOT NULL DEFAULT FALSE,
    status       TEXT        NOT NULL DEFAULT 'pending',
    error        TEXT        NOT NULL DEFAULT '',
    executed_at  TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_action_requests_cluster ON action_requests (cluster_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_action_requests_status ON action_requests (status);

-- +goose Down
DROP SCHEMA IF EXISTS action CASCADE;
