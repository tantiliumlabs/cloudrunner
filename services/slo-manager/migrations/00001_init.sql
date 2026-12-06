-- +goose Up
CREATE SCHEMA IF NOT EXISTS slos;

CREATE TABLE IF NOT EXISTS slos.slos (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    service     TEXT NOT NULL,
    namespace   TEXT NOT NULL DEFAULT '',
    type        TEXT NOT NULL,
    target      FLOAT NOT NULL,
    prom_query  TEXT NOT NULL,
    window_days INT NOT NULL DEFAULT 30,
    description TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_slos_service ON slos.slos(service);

-- +goose Down
DROP TABLE IF EXISTS slos.slos;
DROP SCHEMA IF EXISTS slos;
