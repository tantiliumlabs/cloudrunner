-- +goose Up
CREATE SCHEMA IF NOT EXISTS feedback;

SET search_path TO feedback;

CREATE TABLE IF NOT EXISTS outcome_records (
    id           TEXT        PRIMARY KEY,
    cluster_id   TEXT        NOT NULL,
    request_id   TEXT        NOT NULL,
    decision_id  TEXT        NOT NULL,
    action_type  TEXT        NOT NULL,
    target_kind  TEXT        NOT NULL DEFAULT '',
    target_name  TEXT        NOT NULL DEFAULT '',
    namespace    TEXT        NOT NULL DEFAULT '',
    status       TEXT        NOT NULL,
    error        TEXT        NOT NULL DEFAULT '',
    effective    BOOLEAN,
    validated_at TIMESTAMPTZ,
    executed_at  TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_outcome_cluster ON outcome_records (cluster_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_outcome_request ON outcome_records (request_id);

-- +goose Down
DROP SCHEMA IF EXISTS feedback CASCADE;
