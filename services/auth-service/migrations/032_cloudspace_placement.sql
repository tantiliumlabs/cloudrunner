-- +goose Up
-- Workload placement: where a cloudspace's environments run by default.
--   placement_type = 'tks'      Tantilium Kubernetes Service (the platform's
--                               own host cluster). The default, and how every
--                               cloudspace created before this column behaves.
--   placement_type = 'cluster'  a workload cluster the tenant owns (their EKS,
--                               connected or provisioned); placement_cluster_id
--                               is kubeopera-api's clusters.id.
-- Each environment can override this on its own Tenant resource. Ownership of
-- the referenced cluster is checked in kubeopera-api, which owns that table.
ALTER TABLE cloudspaces
    ADD COLUMN IF NOT EXISTS placement_type VARCHAR(16) NOT NULL DEFAULT 'tks',
    ADD COLUMN IF NOT EXISTS placement_cluster_id VARCHAR(255) NOT NULL DEFAULT '';

ALTER TABLE cloudspaces
    ADD CONSTRAINT cloudspaces_placement_type_valid CHECK (placement_type IN ('tks', 'cluster')),
    ADD CONSTRAINT cloudspaces_placement_cluster_set CHECK (
        (placement_type = 'tks' AND placement_cluster_id = '') OR
        (placement_type = 'cluster' AND placement_cluster_id <> '')
    );

-- +goose Down
ALTER TABLE cloudspaces
    DROP CONSTRAINT IF EXISTS cloudspaces_placement_type_valid,
    DROP CONSTRAINT IF EXISTS cloudspaces_placement_cluster_set;
ALTER TABLE cloudspaces
    DROP COLUMN IF EXISTS placement_type,
    DROP COLUMN IF EXISTS placement_cluster_id;
