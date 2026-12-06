-- +goose Up
-- Purely additive: nullable, unused by any code yet. tenant_id becomes the
-- real parenting/authorization key for CloudSpace in a later migration,
-- once every user has one backfilled (021) and the authorization code
-- switches over -- kept separate so this step has zero behavior change.
ALTER TABLE cloudspaces
    ADD COLUMN IF NOT EXISTS tenant_id UUID REFERENCES tenants(id);

CREATE INDEX IF NOT EXISTS idx_cloudspaces_tenant_id ON cloudspaces(tenant_id);

-- +goose Down
ALTER TABLE cloudspaces DROP COLUMN IF EXISTS tenant_id;
DROP INDEX IF EXISTS idx_cloudspaces_tenant_id;
