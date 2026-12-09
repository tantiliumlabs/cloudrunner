-- +goose Up
-- Telemetry ingest keys: tenant-owned secrets an app uses to send OTLP
-- traces to tracing-gateway. They are not user API keys: they belong to the
-- tenant (so they outlive the person who made them) and they authenticate
-- nothing but telemetry ingest, so one leaked from an app's config can't act
-- as a user. Only the SHA-256 of the key is stored.
CREATE TABLE IF NOT EXISTS telemetry_ingest_keys
(
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name         VARCHAR(255) NOT NULL,
    prefix       VARCHAR(32)  NOT NULL,
    key_hash     VARCHAR(255) NOT NULL UNIQUE,
    signals      TEXT[]       NOT NULL DEFAULT '{traces}',
    created_by   UUID,
    created_at   TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at TIMESTAMP,
    revoked_at   TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_telemetry_ingest_keys_tenant ON telemetry_ingest_keys (tenant_id);

-- +goose Down
DROP TABLE IF EXISTS telemetry_ingest_keys;
