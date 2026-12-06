-- +goose Up
-- +goose StatementBegin

-- A tenant's provisioned data namespace on the host cluster.
CREATE TABLE IF NOT EXISTS tenant_data_namespaces (
    tenant_id  VARCHAR(255) PRIMARY KEY,
    namespace  VARCHAR(63)  NOT NULL UNIQUE,
    storage_key_id VARCHAR(128) NOT NULL DEFAULT '',
    status     VARCHAR(20)  NOT NULL,
    error      TEXT         NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS data_pipelines (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          VARCHAR(255) NOT NULL,
    name               VARCHAR(40)  NOT NULL,
    description        TEXT         NOT NULL DEFAULT '',
    mode               VARCHAR(10)  NOT NULL DEFAULT 'form',
    namespace          VARCHAR(63)  NOT NULL,
    current_version    INT          NOT NULL DEFAULT 1,
    schedule           VARCHAR(100) NOT NULL DEFAULT '',
    timezone           VARCHAR(64)  NOT NULL DEFAULT '',
    concurrency_policy VARCHAR(10)  NOT NULL DEFAULT 'Forbid',
    schedule_paused    BOOLEAN      NOT NULL DEFAULT FALSE,
    created_by         VARCHAR(320) NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT data_pipelines_name_uniq UNIQUE (tenant_id, name)
);

-- Immutable revisions. rendered_yaml is exactly what was applied as
-- template_name; a rollback appends a copy of an old revision.
CREATE TABLE IF NOT EXISTS data_pipeline_versions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_id   UUID         NOT NULL REFERENCES data_pipelines(id) ON DELETE CASCADE,
    version       INT          NOT NULL,
    mode          VARCHAR(10)  NOT NULL,
    spec          JSONB,
    rendered_yaml TEXT         NOT NULL,
    template_name VARCHAR(63)  NOT NULL,
    comment       TEXT         NOT NULL DEFAULT '',
    created_by    VARCHAR(320) NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT data_pipeline_versions_uniq UNIQUE (pipeline_id, version)
);

-- Names and key names only: values live solely in the Kubernetes Secret.
CREATE TABLE IF NOT EXISTS data_secrets (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  VARCHAR(255) NOT NULL,
    name       VARCHAR(42)  NOT NULL,
    keys       JSONB        NOT NULL DEFAULT '[]',
    created_by VARCHAR(320) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT data_secrets_name_uniq UNIQUE (tenant_id, name)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS data_secrets;
DROP TABLE IF EXISTS data_pipeline_versions;
DROP TABLE IF EXISTS data_pipelines;
DROP TABLE IF EXISTS tenant_data_namespaces;
-- +goose StatementEnd
