-- +goose Up
CREATE SCHEMA IF NOT EXISTS registry;

-- One row per agent; current_version names its current agent_versions row.
CREATE TABLE registry.agents (
    id              TEXT        PRIMARY KEY,
    current_version TEXT        NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Every published version, never changed once written.
CREATE TABLE registry.agent_versions (
    agent_id     TEXT        NOT NULL,
    version      TEXT        NOT NULL,
    digest       TEXT        NOT NULL,
    definition   JSONB       NOT NULL,
    card         JSONB       NOT NULL,
    endpoint     TEXT        NOT NULL DEFAULT '',
    eval         JSONB       NOT NULL DEFAULT '{}',
    published_by TEXT        NOT NULL,
    published_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (agent_id, version)
);

CREATE TABLE registry.mcp_servers (
    name         TEXT        PRIMARY KEY,
    entry        JSONB       NOT NULL,
    published_by TEXT        NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE registry.models (
    ref          TEXT        PRIMARY KEY,
    entry        JSONB       NOT NULL,
    published_by TEXT        NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP SCHEMA registry CASCADE;
