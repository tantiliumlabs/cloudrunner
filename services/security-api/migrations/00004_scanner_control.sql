-- +goose Up

-- When the cluster scanners (Trivy, Falco, Kyverno background scans) run:
-- a daily window plus an optional manual start or stop. One row only.
CREATE TABLE IF NOT EXISTS scanner_control (
  id               SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  schedule_enabled BOOLEAN     NOT NULL DEFAULT TRUE,
  days             SMALLINT[]  NOT NULL DEFAULT '{1,2,3,4,5}',
  start_time       TEXT        NOT NULL DEFAULT '10:00',
  duration_minutes INTEGER     NOT NULL DEFAULT 180,
  timezone         TEXT        NOT NULL DEFAULT 'UTC',
  override_mode    TEXT        CHECK (override_mode IN ('run', 'stop')),
  override_until   TIMESTAMPTZ,
  override_by      TEXT,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_by       TEXT        NOT NULL DEFAULT ''
);

INSERT INTO scanner_control (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

-- +goose Down

DROP TABLE IF EXISTS scanner_control;
