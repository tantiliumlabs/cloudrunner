-- +goose Up
-- One row per budget email a cloudspace has been sent. A new cap starts fresh,
-- so raising a budget means its thresholds can warn again.
CREATE TABLE IF NOT EXISTS budget_alerts_sent (
    cloud_space_id TEXT NOT NULL,
    month TEXT NOT NULL,
    kind TEXT NOT NULL,
    pct INTEGER NOT NULL,
    cap_cents BIGINT NOT NULL,
    sent_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (cloud_space_id, month, kind, pct, cap_cents)
);

-- +goose Down
DROP TABLE IF EXISTS budget_alerts_sent;
