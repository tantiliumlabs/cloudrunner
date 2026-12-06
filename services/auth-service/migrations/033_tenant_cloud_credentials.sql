-- +goose Up
-- Tenant-scoped cloud credentials, for tenants who run environments on their
-- own EKS. A tenant credential is always a cross-account IAM role Tantilium
-- assumes with a per-tenant external ID: no access keys, no kubeconfigs.
-- Platform credentials (super admin, cluster-provisioner) are unchanged.
ALTER TABLE cloud_credentials
    DROP CONSTRAINT IF EXISTS cloud_credentials_scope_check;

ALTER TABLE cloud_credentials
    ADD COLUMN IF NOT EXISTS tenant_id UUID,
    -- Generated server side for tenant credentials; the customer puts it in
    -- their role's trust policy (sts:ExternalId). Not a secret, but unique
    -- per tenant so another tenant can't get us to assume this role.
    ADD COLUMN IF NOT EXISTS external_id VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE cloud_credentials
    ADD CONSTRAINT cloud_credentials_scope_valid CHECK (scope IN ('platform', 'tenant')),
    ADD CONSTRAINT cloud_credentials_scope_owner CHECK (
        (scope = 'platform' AND tenant_id IS NULL) OR
        (scope = 'tenant' AND tenant_id IS NOT NULL AND credential_type = 'assume_role' AND external_id <> '')
    );

CREATE INDEX IF NOT EXISTS idx_cloud_credentials_tenant_id
    ON cloud_credentials (tenant_id) WHERE tenant_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_cloud_credentials_tenant_id;
DELETE FROM cloud_credentials WHERE scope = 'tenant';
ALTER TABLE cloud_credentials
    DROP CONSTRAINT IF EXISTS cloud_credentials_scope_valid,
    DROP CONSTRAINT IF EXISTS cloud_credentials_scope_owner;
ALTER TABLE cloud_credentials
    DROP COLUMN IF EXISTS tenant_id,
    DROP COLUMN IF EXISTS external_id;
ALTER TABLE cloud_credentials
    ADD CONSTRAINT cloud_credentials_scope_check CHECK (scope = 'platform');
