-- +goose Up
CREATE SCHEMA IF NOT EXISTS plimsoll;

-- One row per pool and hour; steps holds its twelve 5-minute samples,
-- keyed by their index in the hour ("0".."11"), each an object of the
-- values that were known.
CREATE TABLE plimsoll.samples (
    cluster_id TEXT        NOT NULL,
    pool       TEXT        NOT NULL,
    hour       TIMESTAMPTZ NOT NULL,
    steps      JSONB       NOT NULL DEFAULT '{}',
    PRIMARY KEY (cluster_id, pool, hour)
);
CREATE INDEX samples_hour_idx ON plimsoll.samples (hour);

-- A forecast for one step, and once the step has passed, what happened.
CREATE TABLE plimsoll.forecasts (
    cluster_id TEXT             NOT NULL,
    pool       TEXT             NOT NULL,
    resource   TEXT             NOT NULL,
    target     TIMESTAMPTZ      NOT NULL,
    made_at    TIMESTAMPTZ      NOT NULL,
    model      TEXT             NOT NULL,
    p50        DOUBLE PRECISION NOT NULL,
    p90        DOUBLE PRECISION NOT NULL,
    p99        DOUBLE PRECISION NOT NULL,
    actual     DOUBLE PRECISION,
    PRIMARY KEY (cluster_id, pool, resource, target)
);
CREATE INDEX forecasts_target_idx ON plimsoll.forecasts (target);

CREATE TABLE plimsoll.decisions (
    id         BIGSERIAL   PRIMARY KEY,
    cluster_id TEXT        NOT NULL,
    pool       TEXT        NOT NULL,
    made_at    TIMESTAMPTZ NOT NULL,
    mode       TEXT        NOT NULL,
    action     TEXT        NOT NULL,
    applied    BOOLEAN     NOT NULL DEFAULT false,
    verdict    TEXT        NOT NULL,
    plan       JSONB       NOT NULL
);
CREATE INDEX decisions_cluster_made_idx ON plimsoll.decisions (cluster_id, made_at DESC);
CREATE INDEX decisions_made_idx ON plimsoll.decisions (made_at);

-- +goose Down
DROP SCHEMA plimsoll CASCADE;
