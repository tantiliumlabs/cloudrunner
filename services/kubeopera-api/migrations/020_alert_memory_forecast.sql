-- +goose Up
ALTER TABLE alert_rules DROP CONSTRAINT IF EXISTS alert_rules_kind_check;
ALTER TABLE alert_rules ADD CONSTRAINT alert_rules_kind_check
    CHECK (kind IN ('app_down', 'error_rate', 'latency_p95', 'cpu', 'memory', 'restarts', 'memory_forecast'));

-- +goose Down
DELETE FROM alert_rules WHERE kind = 'memory_forecast';
ALTER TABLE alert_rules DROP CONSTRAINT IF EXISTS alert_rules_kind_check;
ALTER TABLE alert_rules ADD CONSTRAINT alert_rules_kind_check
    CHECK (kind IN ('app_down', 'error_rate', 'latency_p95', 'cpu', 'memory', 'restarts'));
