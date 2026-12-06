-- +goose Up
-- No `clusters` entity has ever existed in this service -- ListClusters/
-- GetCluster were hardcoded two-fake-cluster literals with no DB behind
-- them at all. This table backs real self-registration first (the cluster
-- kubeopera-api itself is already running in, via its own in-cluster
-- ServiceAccount identity), with connecting-an-existing-cluster and
-- provisioning-a-new-one designed into the same shape for later phases
-- (source/status/kubeconfig_secret/host_cluster_ref are already sized for
-- those, even though nothing populates them yet).
CREATE TABLE IF NOT EXISTS clusters (
    id                 VARCHAR(255) PRIMARY KEY,
    name               VARCHAR(255) NOT NULL,
    provider           VARCHAR(32)  NOT NULL DEFAULT 'unknown',
    region             VARCHAR(64)  NOT NULL DEFAULT '',
    source             VARCHAR(32)  NOT NULL,
    is_host            BOOLEAN      NOT NULL DEFAULT false,
    status             VARCHAR(32)  NOT NULL DEFAULT 'pending',
    kubernetes_version VARCHAR(32)  NOT NULL DEFAULT '',
    node_count         INT          NOT NULL DEFAULT 0,
    ready_node_count   INT          NOT NULL DEFAULT 0,
    kubeconfig_secret  VARCHAR(255) NOT NULL DEFAULT '',
    host_cluster_ref   VARCHAR(255) NOT NULL DEFAULT '',
    cluster_uid        VARCHAR(64)  NOT NULL DEFAULT '',
    message            TEXT         NOT NULL DEFAULT '',
    created_by         VARCHAR(255) NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ  NOT NULL DEFAULT now()
);

-- Enforces "at most one host cluster" at the DB layer, not just app logic --
-- the actual mechanism the self-registration handler relies on to avoid a
-- race between two concurrent "Register this cluster" calls.
CREATE UNIQUE INDEX IF NOT EXISTS idx_clusters_is_host_true
    ON clusters (is_host) WHERE is_host = true;

-- cluster_uid (the target cluster's own kube-system namespace UID -- a
-- standard, stable per-cluster fingerprint) is the real idempotency key for
-- re-registration, more robust than matching on name. Partial index since
-- connected/provisioned clusters may not have one populated yet in later
-- phases.
CREATE UNIQUE INDEX IF NOT EXISTS idx_clusters_cluster_uid
    ON clusters (cluster_uid) WHERE cluster_uid != '';

-- +goose Down
DROP INDEX IF EXISTS idx_clusters_cluster_uid;
DROP INDEX IF EXISTS idx_clusters_is_host_true;
DROP TABLE IF EXISTS clusters;
