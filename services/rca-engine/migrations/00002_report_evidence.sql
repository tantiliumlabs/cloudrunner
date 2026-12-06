-- +goose Up
-- Incident-scoped reports (RCA_INCIDENT_SCOPE=on) carry structured evidence
-- and say which scope produced them. Defaults keep older binaries working.
ALTER TABLE rca.reports
    ADD COLUMN IF NOT EXISTS evidence JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN IF NOT EXISTS scope    TEXT  NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE rca.reports
    DROP COLUMN IF EXISTS scope,
    DROP COLUMN IF EXISTS evidence;
