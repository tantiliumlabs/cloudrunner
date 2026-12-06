-- +goose Up
-- cloud_credentials holds cloud-provider credentials used by
-- cluster-provisioner to run Terraform against a real cloud account
-- (Phase 15, Tier 2). Unlike ai_credentials, this is platform-scope only --
-- provisioning a host cluster is a super_admin-only platform operation,
-- never a tenant-facing capability, so there is no tenant dimension and no
-- sharing/quota concept at all. The key material is reversibly encrypted
-- (crypto.CryptoService, AES-256-GCM, same mechanism and convention as
-- ai_credentials.encrypted_key) since it has to be replayed to the target
-- cloud provider's API on every provisioning call.
CREATE TABLE IF NOT EXISTS cloud_credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scope VARCHAR(20) NOT NULL DEFAULT 'platform' CHECK (scope = 'platform'),
    provider VARCHAR(50) NOT NULL,
    credential_type VARCHAR(20) NOT NULL CHECK (credential_type IN ('access_key', 'assume_role')),
    encrypted_payload BYTEA NOT NULL,
    key_last4 VARCHAR(4) NOT NULL,
    label VARCHAR(255) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_cloud_credentials_provider
    ON cloud_credentials (provider);

-- +goose Down
DROP TABLE IF EXISTS cloud_credentials;
