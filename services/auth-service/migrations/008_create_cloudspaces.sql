-- +goose Up
-- Create cloudspaces table
CREATE TABLE IF NOT EXISTS cloudspaces (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    space_name VARCHAR(255) NOT NULL UNIQUE,
    cpu INTEGER NOT NULL DEFAULT 0,
    memory INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_cloudspaces_space_name ON cloudspaces(space_name);
CREATE INDEX IF NOT EXISTS idx_cloudspaces_deleted_at ON cloudspaces(deleted_at);

-- +goose Down
DROP TABLE IF EXISTS cloudspaces;
