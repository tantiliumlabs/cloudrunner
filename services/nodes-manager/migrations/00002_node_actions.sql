-- +goose Up
-- Audit trail for node actions taken from the super admin UI: cordon,
-- uncordon, drain (start and outcome) and node group resizes.
CREATE TABLE nodes.node_actions (
    id          TEXT PRIMARY KEY,
    cluster_id  TEXT NOT NULL,
    target      TEXT NOT NULL,
    action      TEXT NOT NULL,
    actor       TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    force       BOOLEAN NOT NULL DEFAULT FALSE,
    before      TEXT NOT NULL DEFAULT '',
    after       TEXT NOT NULL DEFAULT '',
    result      TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_node_actions_target ON nodes.node_actions(cluster_id, target, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS nodes.node_actions;
