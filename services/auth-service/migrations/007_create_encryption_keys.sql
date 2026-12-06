-- +goose Up
-- Create encryption_keys table
CREATE TABLE IF NOT EXISTS encryption_keys
(
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    key_data BYTEA NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    rotated_at TIMESTAMP
);

-- Create index
CREATE INDEX IF NOT EXISTS idx_encryption_keys_version ON encryption_keys(version);
CREATE INDEX IF NOT EXISTS idx_encryption_keys_is_active ON encryption_keys(is_active);

-- +goose Down
DROP TABLE IF EXISTS encryption_keys;
