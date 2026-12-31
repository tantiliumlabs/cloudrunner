-- +goose Up
-- Limits set on the Capacity page; they win over the settings resources.
-- pool '' is the cluster's own row. A NULL isn't set on the page.
CREATE TABLE plimsoll.limits (
    cluster_id         TEXT             NOT NULL,
    pool               TEXT             NOT NULL DEFAULT '',
    max_nodes          INT,
    max_nodes_per_hour INT,
    max_hourly_cost    DOUBLE PRECISION,
    min_nodes          INT,
    node_hourly_cost   DOUBLE PRECISION,
    set_by             TEXT             NOT NULL,
    set_at             TIMESTAMPTZ      NOT NULL,
    staff              BOOLEAN          NOT NULL,
    PRIMARY KEY (cluster_id, pool)
);

-- Every change, with what was set before and after.
CREATE TABLE plimsoll.limit_changes (
    id         BIGSERIAL   PRIMARY KEY,
    cluster_id TEXT        NOT NULL,
    pool       TEXT        NOT NULL DEFAULT '',
    changed_by TEXT        NOT NULL,
    staff      BOOLEAN     NOT NULL,
    changed_at TIMESTAMPTZ NOT NULL,
    old        JSONB       NOT NULL,
    new        JSONB       NOT NULL
);
CREATE INDEX limit_changes_cluster_idx ON plimsoll.limit_changes (cluster_id, changed_at DESC);

-- +goose Down
DROP TABLE IF EXISTS plimsoll.limit_changes;
DROP TABLE IF EXISTS plimsoll.limits;
