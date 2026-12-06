-- +goose Up
ALTER TABLE apps
    ADD COLUMN IF NOT EXISTS tenant_id VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cloud_space_id VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS domain_type VARCHAR(100) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS business_description TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_apps_tenant_id ON apps(tenant_id);
CREATE INDEX IF NOT EXISTS idx_apps_cloud_space_id ON apps(cloud_space_id);

-- +goose Down
ALTER TABLE apps
    DROP COLUMN IF EXISTS tenant_id,
    DROP COLUMN IF EXISTS cloud_space_id,
    DROP COLUMN IF EXISTS domain_type,
    DROP COLUMN IF EXISTS business_description;
