-- +goose Up
-- Support tickets table

CREATE TABLE IF NOT EXISTS support_tickets (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id       TEXT NOT NULL UNIQUE
                    DEFAULT 'TKT-' || upper(substr(md5(gen_random_uuid()::text), 1, 8)),
    title           TEXT NOT NULL,
    description     TEXT NOT NULL,
    category        TEXT NOT NULL CHECK (category IN ('technical','billing','onboarding','general')),
    priority        TEXT NOT NULL DEFAULT 'medium'
                    CHECK (priority IN ('low','medium','high','urgent')),
    status          TEXT NOT NULL DEFAULT 'open'
                    CHECK (status IN ('open','in_progress','resolved','closed')),
    tenant_id       TEXT,
    assigned_to     TEXT,
    internal_notes  TEXT,
    escalated       BOOL NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at     TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_support_tickets_tenant
    ON support_tickets(tenant_id);
CREATE INDEX IF NOT EXISTS idx_support_tickets_status
    ON support_tickets(status);
CREATE INDEX IF NOT EXISTS idx_support_tickets_priority
    ON support_tickets(priority, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS support_tickets;
