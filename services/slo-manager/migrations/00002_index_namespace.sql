-- +goose Up
CREATE INDEX IF NOT EXISTS idx_slos_namespace ON slos.slos(namespace);

-- +goose Down
DROP INDEX IF EXISTS slos.idx_slos_namespace;
