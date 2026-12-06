-- +goose Up
CREATE SCHEMA IF NOT EXISTS agents;

CREATE TABLE agents.runs (
    id          TEXT PRIMARY KEY,
    agent_type  TEXT NOT NULL,
    cluster_id  TEXT NOT NULL DEFAULT '',
    trigger     TEXT NOT NULL DEFAULT 'manual',
    prompt      TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'pending',
    summary     TEXT NOT NULL DEFAULT '',
    tokens_used INT  NOT NULL DEFAULT 0,
    started_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

CREATE TABLE agents.messages (
    id         TEXT PRIMARY KEY,
    run_id     TEXT NOT NULL REFERENCES agents.runs(id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    content    TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE agents.tool_calls (
    id          TEXT PRIMARY KEY,
    run_id      TEXT NOT NULL REFERENCES agents.runs(id) ON DELETE CASCADE,
    tool_name   TEXT NOT NULL,
    input       TEXT NOT NULL DEFAULT '',
    output      TEXT NOT NULL DEFAULT '',
    duration_ms BIGINT NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_runs_cluster_id ON agents.runs(cluster_id);
CREATE INDEX idx_runs_status     ON agents.runs(status);
CREATE INDEX idx_runs_started_at ON agents.runs(started_at DESC);
CREATE INDEX idx_tool_calls_run  ON agents.tool_calls(run_id);

-- +goose Down
DROP TABLE IF EXISTS agents.tool_calls;
DROP TABLE IF EXISTS agents.messages;
DROP TABLE IF EXISTS agents.runs;
DROP SCHEMA IF EXISTS agents;
