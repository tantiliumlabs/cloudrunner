-- +goose Up
-- What the model thought and said on each turn (agents.messages, unused until
-- now) and whether a tool call failed, so a finished run can be read back.
ALTER TABLE agents.messages   ADD COLUMN attempt  INT     NOT NULL DEFAULT 1;
ALTER TABLE agents.tool_calls ADD COLUMN attempt  INT     NOT NULL DEFAULT 1;
ALTER TABLE agents.tool_calls ADD COLUMN is_error BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_messages_run ON agents.messages(run_id);

-- +goose Down
DROP INDEX agents.idx_messages_run;
ALTER TABLE agents.tool_calls DROP COLUMN is_error;
ALTER TABLE agents.tool_calls DROP COLUMN attempt;
ALTER TABLE agents.messages   DROP COLUMN attempt;
