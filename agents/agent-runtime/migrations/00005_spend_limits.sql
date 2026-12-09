-- +goose Up
-- B3: monthly AI spend caps set by platform staff (Symphony). A row overrides
-- the AGENT_*_MONTHLY_BUDGET_USD env values; 0 means no cap.
--   scope 'platform'        calls with no tenant
--   scope 'tenant_default'  every tenant without its own row
--   scope '<tenant id>'     one tenant
CREATE TABLE agents.spend_limits (
    scope       TEXT          PRIMARY KEY,
    monthly_usd NUMERIC(12,2) NOT NULL CHECK (monthly_usd >= 0),
    updated_by  TEXT          NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE agents.spend_limits;
