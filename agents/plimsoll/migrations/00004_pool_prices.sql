-- +goose Up
-- The last price nodes-manager gave for every node of a pool, kept for
-- when the pool is empty and has no nodes to price.
CREATE TABLE plimsoll.pool_prices (
    cluster_id       TEXT             NOT NULL,
    pool             TEXT             NOT NULL,
    node_hourly_cost DOUBLE PRECISION NOT NULL,
    source           TEXT             NOT NULL,
    seen_at          TIMESTAMPTZ      NOT NULL,
    PRIMARY KEY (cluster_id, pool)
);

-- The price a decision was judged with ({pool, node_hourly_cost,
-- hourly_cost, source, missing}).
ALTER TABLE plimsoll.decisions ADD COLUMN price JSONB;

-- +goose Down
ALTER TABLE plimsoll.decisions DROP COLUMN IF EXISTS price;
DROP TABLE IF EXISTS plimsoll.pool_prices;
