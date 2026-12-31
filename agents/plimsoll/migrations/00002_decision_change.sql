-- +goose Up
-- What a decision asked of nodes-manager, and its result. The hourly limit
-- on added nodes sums nodes_added over applied decisions.
ALTER TABLE plimsoll.decisions ADD COLUMN change JSONB;
CREATE INDEX decisions_applied_idx ON plimsoll.decisions (cluster_id, pool, made_at) WHERE applied;

-- +goose Down
DROP INDEX IF EXISTS plimsoll.decisions_applied_idx;
ALTER TABLE plimsoll.decisions DROP COLUMN IF EXISTS change;
