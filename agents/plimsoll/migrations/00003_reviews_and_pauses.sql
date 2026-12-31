-- +goose Up
-- A review of a shrink that takes more than a fifth of a pool. agent and
-- person are opinions ({approve, reason, by, at}); the person's counts.
CREATE TABLE plimsoll.reviews (
    id          BIGSERIAL   PRIMARY KEY,
    cluster_id  TEXT        NOT NULL,
    pool        TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    nodes       INT         NOT NULL,
    pool_nodes  INT         NOT NULL,
    plan        JSONB       NOT NULL,
    run_id      TEXT        NOT NULL DEFAULT '',
    agent       JSONB,
    agent_error TEXT        NOT NULL DEFAULT '',
    person      JSONB
);
CREATE INDEX reviews_pool_idx ON plimsoll.reviews (cluster_id, pool, created_at DESC);
CREATE INDEX reviews_created_idx ON plimsoll.reviews (created_at DESC);

-- A row is a pause in force; '*' is every cluster.
CREATE TABLE plimsoll.pauses (
    cluster_id TEXT        PRIMARY KEY,
    reason     TEXT        NOT NULL DEFAULT '',
    paused_by  TEXT        NOT NULL,
    paused_at  TIMESTAMPTZ NOT NULL,
    staff      BOOLEAN     NOT NULL
);

ALTER TABLE plimsoll.decisions ADD COLUMN explain_run TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE plimsoll.decisions DROP COLUMN IF EXISTS explain_run;
DROP TABLE IF EXISTS plimsoll.pauses;
DROP TABLE IF EXISTS plimsoll.reviews;
