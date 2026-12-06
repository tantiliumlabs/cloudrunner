-- +goose Up
-- Tenant is the real customer/user boundary (1 per customer, created at
-- signup). CloudSpaces (018/019) become pure infra/billing containers
-- under a Tenant -- see migration 021 for the plan this is step 1 of.
CREATE TABLE IF NOT EXISTS tenants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_name VARCHAR(255) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_tenants_deleted_at ON tenants(deleted_at);

-- +goose Down
DROP TABLE IF EXISTS tenants;
