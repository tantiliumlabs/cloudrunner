-- +goose Up
-- Schema is created dynamically by the service using TENANT_ID env var.
-- This migration runs inside the already-created per-tenant schema.

CREATE TABLE IF NOT EXISTS app_profiles (
    app_id               TEXT        PRIMARY KEY,
    app_name             TEXT        NOT NULL DEFAULT '',
    namespace            TEXT        NOT NULL DEFAULT '',
    kind                 TEXT        NOT NULL DEFAULT 'Deployment',
    domain_type          TEXT        NOT NULL,
    business_description TEXT        NOT NULL DEFAULT '',
    priorities           TEXT[]      NOT NULL DEFAULT '{}',
    sla_target_ms        INTEGER     NOT NULL DEFAULT 500,
    peak_traffic_pattern TEXT        NOT NULL DEFAULT '',
    classified_by        TEXT        NOT NULL DEFAULT 'heuristic',
    classification_conf  REAL        NOT NULL DEFAULT 0,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS app_advice (
    id             TEXT        PRIMARY KEY,
    app_id         TEXT        NOT NULL,
    mode           TEXT        NOT NULL,
    category       TEXT        NOT NULL,
    priority       TEXT        NOT NULL,
    title          TEXT        NOT NULL DEFAULT '',
    description    TEXT        NOT NULL DEFAULT '',
    domain_context TEXT        NOT NULL DEFAULT '',
    impact         TEXT        NOT NULL DEFAULT '',
    action         TEXT        NOT NULL DEFAULT '',
    risk_score     DOUBLE PRECISION NOT NULL DEFAULT 0,
    status         TEXT        NOT NULL DEFAULT 'active',
    generated_at   TIMESTAMPTZ NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS sessions (
    id          TEXT        PRIMARY KEY,
    app_id      TEXT        NOT NULL,
    mode        TEXT        NOT NULL DEFAULT 'query',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS session_messages (
    id         TEXT        PRIMARY KEY,
    session_id TEXT        NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    role       TEXT        NOT NULL,
    content    TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_advice_app     ON app_advice (app_id, generated_at DESC);
CREATE INDEX IF NOT EXISTS idx_advice_status  ON app_advice (status);
CREATE INDEX IF NOT EXISTS idx_sessions_app   ON sessions (app_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_messages_sess  ON session_messages (session_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS session_messages;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS app_advice;
DROP TABLE IF EXISTS app_profiles;
