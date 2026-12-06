-- +goose Up
CREATE SCHEMA IF NOT EXISTS nodes;

CREATE TABLE nodes.nodes (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL,
    cluster_id              TEXT NOT NULL DEFAULT '',
    state                   TEXT NOT NULL,
    cloud_provider          TEXT NOT NULL DEFAULT '',
    instance_id             TEXT NOT NULL DEFAULT '',
    instance_type           TEXT NOT NULL DEFAULT '',
    zone                    TEXT NOT NULL DEFAULT '',
    total_cpu_millis        BIGINT NOT NULL DEFAULT 0,
    total_memory_bytes      BIGINT NOT NULL DEFAULT 0,
    total_storage_bytes     BIGINT NOT NULL DEFAULT 0,
    total_gpus              INT NOT NULL DEFAULT 0,
    allocated_cpu_millis    BIGINT NOT NULL DEFAULT 0,
    allocated_memory_bytes  BIGINT NOT NULL DEFAULT 0,
    allocated_storage_bytes BIGINT NOT NULL DEFAULT 0,
    allocated_gpus          INT NOT NULL DEFAULT 0,
    labels                  JSONB NOT NULL DEFAULT '{}',
    taints                  JSONB NOT NULL DEFAULT '[]',
    conditions              JSONB NOT NULL DEFAULT '[]',
    pods                    JSONB NOT NULL DEFAULT '[]',
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    provisioning_started_at TIMESTAMPTZ,
    provisioning_completed_at TIMESTAMPTZ,
    deprovisioning_started_at TIMESTAMPTZ
);

CREATE TABLE nodes.scaling_events (
    id              TEXT PRIMARY KEY,
    cluster_id      TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending',
    nodes_added     INT NOT NULL DEFAULT 0,
    nodes_removed   INT NOT NULL DEFAULT 0,
    nodes_affected  JSONB NOT NULL DEFAULT '[]',
    reason          TEXT NOT NULL DEFAULT '',
    savings_usd     FLOAT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at    TIMESTAMPTZ
);

CREATE TABLE nodes.scheduling_decisions (
    id              TEXT PRIMARY KEY,
    cluster_id      TEXT NOT NULL,
    pod_name        TEXT NOT NULL,
    namespace       TEXT NOT NULL DEFAULT '',
    selected_node   TEXT NOT NULL DEFAULT '',
    workload_class  TEXT NOT NULL DEFAULT '',
    total_score     FLOAT NOT NULL DEFAULT 0,
    dimensions      JSONB NOT NULL DEFAULT '{}',
    rationale       TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_nodes_cluster_id   ON nodes.nodes(cluster_id);
CREATE INDEX idx_nodes_state        ON nodes.nodes(state);
CREATE INDEX idx_events_cluster_id  ON nodes.scaling_events(cluster_id);
CREATE INDEX idx_events_type        ON nodes.scaling_events(event_type);
CREATE INDEX idx_decisions_cluster  ON nodes.scheduling_decisions(cluster_id);
CREATE INDEX idx_decisions_pod      ON nodes.scheduling_decisions(pod_name);

-- +goose Down
DROP SCHEMA IF EXISTS nodes CASCADE;
