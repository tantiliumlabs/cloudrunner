-- +goose Up
-- CloudSpace settings for the tenant setup flow and the cloudspace home:
-- where the cloudspace runs (provider/region), its monthly budget cap and
-- alerting, and the inputs the monthly report uses to estimate engineer
-- time saved. Every column is defaulted or nullable, so binaries built
-- before this migration keep reading and writing cloudspaces unchanged.
ALTER TABLE cloudspaces
    ADD COLUMN IF NOT EXISTS provider VARCHAR(32) NOT NULL DEFAULT 'aws',
    ADD COLUMN IF NOT EXISTS region VARCHAR(64) NOT NULL DEFAULT '',
    -- NULL = no cap set.
    ADD COLUMN IF NOT EXISTS budget_cap_cents BIGINT,
    ADD COLUMN IF NOT EXISTS budget_currency VARCHAR(3) NOT NULL DEFAULT 'GBP',
    ADD COLUMN IF NOT EXISTS budget_mode VARCHAR(32) NOT NULL DEFAULT 'alert',
    ADD COLUMN IF NOT EXISTS budget_alert_pcts INTEGER[] NOT NULL DEFAULT '{80,100}',
    -- NULL = use the report's built-in defaults.
    ADD COLUMN IF NOT EXISTS report_hourly_rate_cents BIGINT,
    ADD COLUMN IF NOT EXISTS report_manual_incident_minutes INTEGER,
    ADD COLUMN IF NOT EXISTS report_manual_deploy_minutes INTEGER;

ALTER TABLE cloudspaces
    ADD CONSTRAINT cloudspaces_budget_cap_nonneg CHECK (budget_cap_cents IS NULL OR budget_cap_cents >= 0),
    ADD CONSTRAINT cloudspaces_budget_mode_valid CHECK (budget_mode IN ('alert', 'pause_previews'));

-- +goose Down
ALTER TABLE cloudspaces
    DROP CONSTRAINT IF EXISTS cloudspaces_budget_cap_nonneg,
    DROP CONSTRAINT IF EXISTS cloudspaces_budget_mode_valid;

ALTER TABLE cloudspaces
    DROP COLUMN IF EXISTS provider,
    DROP COLUMN IF EXISTS region,
    DROP COLUMN IF EXISTS budget_cap_cents,
    DROP COLUMN IF EXISTS budget_currency,
    DROP COLUMN IF EXISTS budget_mode,
    DROP COLUMN IF EXISTS budget_alert_pcts,
    DROP COLUMN IF EXISTS report_hourly_rate_cents,
    DROP COLUMN IF EXISTS report_manual_incident_minutes,
    DROP COLUMN IF EXISTS report_manual_deploy_minutes;
