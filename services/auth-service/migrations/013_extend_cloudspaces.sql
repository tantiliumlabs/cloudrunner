-- +goose Up
ALTER TABLE cloudspaces
    ADD COLUMN IF NOT EXISTS owner_id UUID,
    ADD COLUMN IF NOT EXISTS vcluster_id VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS status VARCHAR(50) NOT NULL DEFAULT 'active',
    ADD COLUMN IF NOT EXISTS is_default BOOLEAN NOT NULL DEFAULT false;

CREATE INDEX IF NOT EXISTS idx_cloudspaces_owner_id ON cloudspaces(owner_id);
CREATE INDEX IF NOT EXISTS idx_cloudspaces_default ON cloudspaces(owner_id, is_default) WHERE is_default = true;

-- +goose Down
ALTER TABLE cloudspaces
    DROP COLUMN IF EXISTS owner_id,
    DROP COLUMN IF EXISTS vcluster_id,
    DROP COLUMN IF EXISTS status,
    DROP COLUMN IF EXISTS is_default;

DROP INDEX IF EXISTS idx_cloudspaces_owner_id;
DROP INDEX IF EXISTS idx_cloudspaces_default;
