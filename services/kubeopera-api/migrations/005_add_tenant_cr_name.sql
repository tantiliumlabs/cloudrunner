-- +goose Up
-- A CloudSpace can legitimately own multiple Tenant CRs/vClusters, but
-- nothing previously let a caller target a specific one -- CreateApp,
-- ListVClusterPods/Events, and both Go resolvers (kubeopera-api's
-- TenantClientResolver, app-controller's tenant_resolver.go) all silently
-- resolved to "whichever Ready vCluster is listed first," non-deterministic
-- whenever more than one exists. tenant_cr_name pins an app to one Tenant
-- CR by its Kubernetes object name (the only value that can Get/Delete a
-- specific CR unambiguously). Empty means "fall back to the old
-- list-and-take-first-Ready behavior" -- required for every app created
-- before this column existed.
ALTER TABLE apps
    ADD COLUMN IF NOT EXISTS tenant_cr_name VARCHAR(255) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_apps_tenant_cr_name ON apps(tenant_cr_name);

-- +goose Down
DROP INDEX IF EXISTS idx_apps_tenant_cr_name;
ALTER TABLE apps
    DROP COLUMN IF EXISTS tenant_cr_name;
