-- +goose Up
-- +goose StatementBegin

-- KubeOpera RBAC on top of Argo's: a tenant sees (and, unless a viewer,
-- acts on) Workflows in these (cluster, namespace) pairs in addition to its
-- own runs -- whatever the cluster's own Argo RBAC allows. Granted by
-- super_admins only.
CREATE TABLE IF NOT EXISTS workflow_access_grants (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  VARCHAR(255) NOT NULL,
    cluster_id VARCHAR(255) NOT NULL,
    namespace  VARCHAR(253) NOT NULL,
    granted_by VARCHAR(320) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT workflow_access_grants_uniq UNIQUE (tenant_id, cluster_id, namespace)
);
CREATE INDEX IF NOT EXISTS workflow_access_grants_tenant_idx ON workflow_access_grants (tenant_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS workflow_access_grants;
-- +goose StatementEnd
