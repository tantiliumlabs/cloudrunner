-- +goose Up
-- NULL only for Super Admin (platform-wide, no tenant). Every Customer
-- gets one backfilled by migration 021.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS tenant_id UUID REFERENCES tenants(id);

CREATE INDEX IF NOT EXISTS idx_users_tenant_id ON users(tenant_id);

-- +goose Down
ALTER TABLE users DROP COLUMN IF EXISTS tenant_id;
