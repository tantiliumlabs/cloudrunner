-- +goose Up
CREATE TABLE agents.approvals (
    id            TEXT PRIMARY KEY,
    run_id        TEXT NOT NULL,
    agent_type    TEXT NOT NULL,
    tenant_id     TEXT NOT NULL DEFAULT '',
    trigger       TEXT NOT NULL DEFAULT '',
    tool          TEXT NOT NULL,
    payload       TEXT NOT NULL,
    payload_hash  TEXT NOT NULL,
    plan          TEXT NOT NULL DEFAULT '',
    rule          TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL,
    result        TEXT NOT NULL DEFAULT '',
    decided_by    TEXT NOT NULL DEFAULT '',
    decision_note TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL,
    decided_at    TIMESTAMPTZ
);
CREATE INDEX idx_approvals_status ON agents.approvals(status, created_at DESC);
CREATE INDEX idx_approvals_tenant ON agents.approvals(tenant_id, status);
CREATE INDEX idx_approvals_run ON agents.approvals(run_id);

-- +goose Down
DROP TABLE IF EXISTS agents.approvals;
