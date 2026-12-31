-- +goose Up
-- A run's conversation as of its last completed step, so an attempt after a
-- pod loss carries on from there. Deleted when the run finishes.
CREATE TABLE agents.run_checkpoints (
    run_id     TEXT PRIMARY KEY REFERENCES agents.runs(id) ON DELETE CASCADE,
    iterations INT NOT NULL,
    messages   JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One row per change tool call, keyed by the run and the model's call ID
-- (stable when a run resumes). A call already done returns its recorded
-- result; one that started but never finished is not run again.
CREATE TABLE agents.tool_call_keys (
    run_id       TEXT NOT NULL REFERENCES agents.runs(id) ON DELETE CASCADE,
    call_id      TEXT NOT NULL,
    tool         TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'started',
    output       TEXT NOT NULL DEFAULT '',
    is_error     BOOLEAN NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at  TIMESTAMPTZ,
    PRIMARY KEY (run_id, call_id)
);

-- +goose Down
DROP TABLE agents.tool_call_keys;
DROP TABLE agents.run_checkpoints;
