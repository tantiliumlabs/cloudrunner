-- +goose Up
-- Fixes proposed for an app incident (REMEDIATIONS=on): what would change,
-- what else it touches, who approved or rejected it, and whether it worked.
CREATE TABLE IF NOT EXISTS incidents.remediations (
    id                  TEXT PRIMARY KEY,
    incident_id         TEXT        NOT NULL,
    app_id              TEXT        NOT NULL,
    tenant_id           TEXT        NOT NULL DEFAULT '',
    kind                TEXT        NOT NULL, -- rollback | raise_memory
    rank                INT         NOT NULL DEFAULT 0, -- 0 = recommended
    status              TEXT        NOT NULL, -- proposed | applying | verifying | succeeded | failed | rejected | undone
    title               TEXT        NOT NULL DEFAULT '',
    rationale           TEXT        NOT NULL DEFAULT '',
    target_revision     INT         NOT NULL DEFAULT 0,
    target_image        TEXT        NOT NULL DEFAULT '',
    from_revision       INT         NOT NULL DEFAULT 0,
    from_image          TEXT        NOT NULL DEFAULT '',
    memory_limit        TEXT        NOT NULL DEFAULT '',
    from_memory_limit   TEXT        NOT NULL DEFAULT '',
    from_memory_request TEXT        NOT NULL DEFAULT '',
    blast_radius        JSONB       NOT NULL DEFAULT '{}',
    evidence            JSONB       NOT NULL DEFAULT '[]',
    checks              JSONB       NOT NULL DEFAULT '[]',
    error               TEXT        NOT NULL DEFAULT '',
    proposed_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_by          TEXT        NOT NULL DEFAULT '',
    decided_at          TIMESTAMPTZ,
    reason              TEXT        NOT NULL DEFAULT '',
    applied_at          TIMESTAMPTZ,
    verify_until        TIMESTAMPTZ,
    finished_at         TIMESTAMPTZ,
    undone_by           TEXT        NOT NULL DEFAULT '',
    undone_at           TIMESTAMPTZ,
    -- One proposal of each kind per incident, so concurrent reads can't
    -- propose the same fix twice.
    UNIQUE (incident_id, kind)
);

CREATE INDEX IF NOT EXISTS idx_remediations_verifying ON incidents.remediations (status)
    WHERE status = 'verifying';

-- +goose Down
DROP TABLE IF EXISTS incidents.remediations;
