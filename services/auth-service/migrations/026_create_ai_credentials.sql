-- +goose Up
-- ai_credentials holds Anthropic API key configuration, either one
-- platform-scope row (tenant_id NULL, at most one per provider -- enforced
-- by the partial unique index below) or one row per tenant. The key
-- material is reversibly encrypted (crypto.CryptoService, AES-256-GCM) --
-- unlike registry_credentials' one-way hashes, the plaintext has to be
-- replayed to the Anthropic API on every call, so it can't be a hash.
-- Resolution policy (see application/aicredential.Service.Resolve): a
-- tenant's own row wins if present; otherwise the platform row is used,
-- gated by sharing_enabled and metered against its quota via
-- ai_usage_events. This single policy covers both deployment models the
-- platform supports without a hardcoded mode flag -- a self-hosted
-- enterprise deployment sets sharing_enabled=true with a quota so every
-- team gets a working default while any team can still override with its
-- own row; a shared-cloud deployment simply never enables sharing, so
-- every tenant is forced to configure its own key.
CREATE TABLE IF NOT EXISTS ai_credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scope VARCHAR(20) NOT NULL CHECK (scope IN ('platform', 'tenant')),
    tenant_id UUID,
    provider VARCHAR(50) NOT NULL DEFAULT 'anthropic',
    encrypted_key BYTEA NOT NULL,
    key_last4 VARCHAR(4) NOT NULL,
    sharing_enabled BOOLEAN NOT NULL DEFAULT false,
    quota_requests_per_day INTEGER,
    quota_tokens_per_month BIGINT,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_credentials_tenant_scope_chk CHECK (
        (scope = 'tenant' AND tenant_id IS NOT NULL) OR
        (scope = 'platform' AND tenant_id IS NULL)
    ),
    UNIQUE (tenant_id, provider)
);

-- Postgres treats NULL as distinct in a plain UNIQUE constraint, so the
-- table-level UNIQUE(tenant_id, provider) above never stops a second
-- platform-scope row on its own -- this partial index closes that gap.
CREATE UNIQUE INDEX IF NOT EXISTS idx_ai_credentials_one_platform_row
    ON ai_credentials (provider)
    WHERE scope = 'platform';

-- ai_usage_events records token usage only for calls served by the
-- platform-scope (shared) key -- a tenant's own key usage isn't the
-- platform's business to meter. Quota checks in Resolve sum recent rows
-- for a tenant rather than maintaining a running counter, matching this
-- codebase's existing "aggregate check against recent events, not hard
-- real-time metering" convention (see cicd-gateway's run summaries).
CREATE TABLE IF NOT EXISTS ai_usage_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    provider VARCHAR(50) NOT NULL DEFAULT 'anthropic',
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ai_usage_events_tenant_created
    ON ai_usage_events (tenant_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS ai_usage_events;
DROP TABLE IF EXISTS ai_credentials;
