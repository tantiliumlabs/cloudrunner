-- +goose Up
-- Workload placement (TKS or a tenant's own EKS). A cluster row now says who
-- owns it and what it is for:
--   purpose = 'platform'  a cluster running (or receiving) the platform itself:
--                         the self-registered host, or a super-admin install.
--   purpose = 'workload'  a tenant-owned cluster that hosts that tenant's
--                         vClusters (connected or provisioned EKS).
--   tenant_id             owner of a workload cluster; '' for platform clusters.
--   is_tks                the Tantilium Kubernetes Service host cluster, where
--                         environments run by default.
-- All columns are defaulted, so binaries built before this migration keep
-- reading and writing clusters unchanged.
ALTER TABLE clusters
    ADD COLUMN IF NOT EXISTS tenant_id VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS purpose   VARCHAR(16)  NOT NULL DEFAULT 'platform',
    ADD COLUMN IF NOT EXISTS is_tks    BOOLEAN      NOT NULL DEFAULT false;

ALTER TABLE clusters
    ADD CONSTRAINT clusters_purpose_valid CHECK (purpose IN ('platform', 'workload')),
    ADD CONSTRAINT clusters_workload_has_tenant CHECK (purpose <> 'workload' OR tenant_id <> ''),
    ADD CONSTRAINT clusters_tks_is_platform CHECK (NOT is_tks OR (purpose = 'platform' AND tenant_id = ''));

-- The self-registered host cluster is TKS.
UPDATE clusters SET is_tks = true WHERE is_host = true;

CREATE INDEX IF NOT EXISTS idx_clusters_tenant_id ON clusters (tenant_id) WHERE tenant_id <> '';

-- +goose Down
DROP INDEX IF EXISTS idx_clusters_tenant_id;
ALTER TABLE clusters
    DROP CONSTRAINT IF EXISTS clusters_purpose_valid,
    DROP CONSTRAINT IF EXISTS clusters_workload_has_tenant,
    DROP CONSTRAINT IF EXISTS clusters_tks_is_platform;
ALTER TABLE clusters
    DROP COLUMN IF EXISTS tenant_id,
    DROP COLUMN IF EXISTS purpose,
    DROP COLUMN IF EXISTS is_tks;
