-- +goose Up
CREATE SCHEMA IF NOT EXISTS recommendation;

SET search_path TO recommendation;

CREATE TABLE IF NOT EXISTS recommendations (
    id           TEXT        PRIMARY KEY,
    cluster_id   TEXT        NOT NULL,
    category     TEXT        NOT NULL,
    priority     TEXT        NOT NULL,
    title        TEXT        NOT NULL,
    description  TEXT        NOT NULL DEFAULT '',
    impact       TEXT        NOT NULL DEFAULT '',
    action       TEXT        NOT NULL DEFAULT '',
    risk_score   DOUBLE PRECISION NOT NULL DEFAULT 0,
    dismissed    BOOLEAN     NOT NULL DEFAULT FALSE,
    generated_at TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_rec_cluster ON recommendations (cluster_id, generated_at DESC);
CREATE INDEX IF NOT EXISTS idx_rec_priority ON recommendations (priority, dismissed);

-- +goose Down
DROP SCHEMA IF EXISTS recommendation CASCADE;
