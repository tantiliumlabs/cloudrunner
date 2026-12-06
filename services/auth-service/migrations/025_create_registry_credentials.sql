-- +goose Up
-- registry_credentials holds one row per tenant, backing KubeOpera's
-- self-hosted OCI registry (see the platform plan's "Revised Phase 9: Self
-- hosted registry with per-tenant credentials", written after GitHub
-- Container Registry's per-tenant scoping was empirically confirmed not to
-- work via any mechanism -- App installation tokens, fine-grained PATs, or
-- package-level access grants). Only sha256 hashes are stored here -- the
-- plaintext secret is generated once by the provisioning endpoint and
-- handed directly into Kubernetes Secrets by the caller (kubeopera-api),
-- never re-read back out of this table. Two separate credentials per
-- tenant (push vs pull) mirror the ephemeral-push/persistent-pull
-- separation build-service already uses for its own git credentials --
-- a tenant's own vCluster only ever holds the pull credential, never the
-- push one, which stays host-cluster-only.
CREATE TABLE IF NOT EXISTS registry_credentials (
    tenant_id UUID PRIMARY KEY,
    push_username VARCHAR(255) NOT NULL UNIQUE,
    push_password_hash VARCHAR(255) NOT NULL,
    pull_username VARCHAR(255) NOT NULL UNIQUE,
    pull_password_hash VARCHAR(255) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- +goose Down
DROP TABLE IF EXISTS registry_credentials;
