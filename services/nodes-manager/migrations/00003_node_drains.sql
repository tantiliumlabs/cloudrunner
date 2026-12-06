-- +goose Up
-- Drains from the super admin UI, so their progress survives a restart of
-- nodes-manager (one replica). A drain still 'running' at startup was cut
-- off by the restart and is marked 'interrupted'.
CREATE TABLE nodes.node_drains (
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL,
    node         TEXT NOT NULL,
    actor        TEXT NOT NULL DEFAULT '',
    reason       TEXT NOT NULL DEFAULT '',
    force        BOOLEAN NOT NULL DEFAULT FALSE,
    surge        BOOLEAN NOT NULL DEFAULT FALSE,
    status       TEXT NOT NULL,
    phase        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    pods         JSONB NOT NULL DEFAULT '[]',
    started_at   TIMESTAMPTZ NOT NULL,
    finished_at  TIMESTAMPTZ
);
CREATE INDEX idx_node_drains_cluster ON nodes.node_drains(cluster_id, started_at DESC);
CREATE INDEX idx_node_drains_running ON nodes.node_drains(status) WHERE status = 'running';

-- +goose Down
DROP TABLE IF EXISTS nodes.node_drains;
