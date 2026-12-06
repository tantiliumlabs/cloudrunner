-- +goose Up
-- SLIs as a good/total pair of PromQL counters with a $__window placeholder,
-- so the same SLO gives its window SLI and its burn rates over 5m..6h.
-- prom_query stays for SLOs written as one ratio query.
ALTER TABLE slos.slos
    ADD COLUMN IF NOT EXISTS good_query  TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS total_query TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS enabled     BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW();
ALTER TABLE slos.slos ALTER COLUMN prom_query SET DEFAULT '';

-- One evaluation per SLO per hour, for history.
CREATE TABLE IF NOT EXISTS slos.slo_evaluations (
    slo_id           TEXT NOT NULL REFERENCES slos.slos (id) ON DELETE CASCADE,
    hour             TIMESTAMPTZ NOT NULL,
    sli              DOUBLE PRECISION,
    budget_remaining DOUBLE PRECISION,
    burn_1h          DOUBLE PRECISION,
    burn_6h          DOUBLE PRECISION,
    PRIMARY KEY (slo_id, hour)
);

-- One on-call alert per SLO, severity and period.
CREATE TABLE IF NOT EXISTS slos.slo_alerts_sent (
    slo_id       TEXT NOT NULL REFERENCES slos.slos (id) ON DELETE CASCADE,
    severity     TEXT NOT NULL,
    period_start TIMESTAMPTZ NOT NULL,
    sent_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (slo_id, severity, period_start)
);

-- The platform's own SLOs, from ingress-nginx and the Flux controllers.
INSERT INTO slos.slos (id, name, service, namespace, type, target, prom_query, good_query, total_query, window_days, description) VALUES
('platform-api-availability', 'Platform API availability', 'kubeopera-api', 'kubeopera-core', 'availability', 0.995, '',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="kubeopera-backend",status!~"5.."}[$__window]))',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="kubeopera-backend"}[$__window]))',
 30, 'Requests to kubeopera-api that did not fail with a 5xx, at the ingress.'),
('platform-api-latency', 'Platform API latency', 'kubeopera-api', 'kubeopera-core', 'latency', 0.95, '',
 'sum(increase(nginx_ingress_controller_request_duration_seconds_bucket{exported_namespace="kubeopera-core",ingress="kubeopera-backend",le=~"^(?:1|1\\.0)$"}[$__window]))',
 'sum(increase(nginx_ingress_controller_request_duration_seconds_count{exported_namespace="kubeopera-core",ingress="kubeopera-backend"}[$__window]))',
 30, 'Requests to kubeopera-api answered within 1 s, at the ingress.'),
('platform-auth-availability', 'Sign-in availability', 'auth-service', 'kubeopera-core', 'availability', 0.999, '',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="authapi",status!~"5.."}[$__window]))',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="authapi"}[$__window]))',
 30, 'Requests to auth-service that did not fail with a 5xx, at the ingress.'),
('platform-frontend-availability', 'Dashboard availability', 'kubeopera-frontend', 'kubeopera-core', 'availability', 0.995, '',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="kubeopera-frontend",status!~"5.."}[$__window]))',
 'sum(increase(nginx_ingress_controller_requests{exported_namespace="kubeopera-core",ingress="kubeopera-frontend"}[$__window]))',
 30, 'Requests to the dashboard that did not fail with a 5xx, at the ingress.'),
('platform-flux-reconcile', 'GitOps reconciles', 'flux', 'flux-system', 'error_rate', 0.99, '',
 'sum(increase(controller_runtime_reconcile_total{namespace="flux-system",result!="error"}[$__window]))',
 'sum(increase(controller_runtime_reconcile_total{namespace="flux-system"}[$__window]))',
 30, 'Flux reconciles (sources, kustomizations, helm releases) that did not end in an error.')
ON CONFLICT (id) DO NOTHING;

-- +goose Down
DELETE FROM slos.slos WHERE id LIKE 'platform-%';
DROP TABLE IF EXISTS slos.slo_alerts_sent;
DROP TABLE IF EXISTS slos.slo_evaluations;
ALTER TABLE slos.slos DROP COLUMN IF EXISTS updated_at, DROP COLUMN IF EXISTS enabled,
    DROP COLUMN IF EXISTS total_query, DROP COLUMN IF EXISTS good_query;
