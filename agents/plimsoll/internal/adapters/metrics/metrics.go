// Package metrics exports Plimsoll's own Prometheus metrics (plimsoll_*).
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

var (
	leading = promauto.NewGauge(prometheus.GaugeOpts{Name: "plimsoll_leader",
		Help: "1 when this replica runs the observer."})
	snapshotOK = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_snapshot_ok",
		Help: "1 when the last snapshot of the cluster succeeded."}, []string{"cluster"})
	snapshotComplete = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_snapshot_complete",
		Help: "1 when the last snapshot covered the whole cluster."}, []string{"cluster"})
	snapshotTime = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_snapshot_timestamp_seconds",
		Help: "When the cluster's last good snapshot was taken."}, []string{"cluster"})
	snapshotErrors = promauto.NewCounterVec(prometheus.CounterOpts{Name: "plimsoll_snapshot_errors_total",
		Help: "Snapshots that failed."}, []string{"cluster"})

	forecastCPU = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_forecast_cpu_millicores",
		Help: "Forecast CPU requests at the lead time."}, []string{"cluster", "pool", "quantile"})
	forecastMemory = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_forecast_memory_bytes",
		Help: "Forecast memory requests at the lead time."}, []string{"cluster", "pool", "quantile"})
	placeholderCPU = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_placeholder_target_cpu_millicores",
		Help: "Placeholder CPU the pool should hold."}, []string{"cluster", "pool"})
	placeholderMemory = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_placeholder_target_memory_bytes",
		Help: "Placeholder memory the pool should hold."}, []string{"cluster", "pool"})
	nodesDelta = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_plan_nodes_delta",
		Help: "Nodes the latest plan would add (+) or free (-)."}, []string{"cluster", "pool"})
	planAction = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_plan_action",
		Help: "1 for the latest plan's action."}, []string{"cluster", "pool", "action", "mode"})
	plans = promauto.NewCounterVec(prometheus.CounterOpts{Name: "plimsoll_plans_total",
		Help: "Plans made, by action."}, []string{"cluster", "action"})
	coverage = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_forecast_p90_coverage_ratio",
		Help: "Share of the last 7 days' steps whose demand stayed at or under the p90 forecast."},
		[]string{"cluster", "pool", "resource"})
	changes = promauto.NewCounterVec(prometheus.CounterOpts{Name: "plimsoll_changes_total",
		Help: "Writes to nodes-manager, by method and result (applied, failed, paused)."},
		[]string{"cluster", "pool", "method", "result"})
	rollbacks = promauto.NewCounterVec(prometheus.CounterOpts{Name: "plimsoll_rollbacks_total",
		Help: "Shrinks undone because pods couldn't be placed afterwards."}, []string{"cluster", "pool"})
	reviews = promauto.NewCounterVec(prometheus.CounterOpts{Name: "plimsoll_reviews_total",
		Help: "Reviews of big shrinks: asked, and the agent's approved, rejected or no_answer."}, []string{"cluster", "pool", "outcome"})
	lead = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "plimsoll_lead_seconds",
		Help: "Lead time planned for (boot time plus a loop), in whole 5-minute steps."}, []string{"cluster", "pool"})
)

// Prometheus implements application.Metrics.
type Prometheus struct{}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (Prometheus) Leading(l bool) { leading.Set(b2f(l)) }

func (Prometheus) Snapshot(cluster string, ok, complete bool, at time.Time) {
	snapshotOK.WithLabelValues(cluster).Set(b2f(ok))
	if !ok {
		snapshotErrors.WithLabelValues(cluster).Inc()
		return
	}
	snapshotComplete.WithLabelValues(cluster).Set(b2f(complete))
	snapshotTime.WithLabelValues(cluster).Set(float64(at.Unix()))
}

func (Prometheus) Plan(p domain.Plan, mode domain.Mode) {
	c, pool := p.Cluster, p.Pool
	for q, v := range map[string]float64{"0.5": p.ForecastCPU.P50, "0.9": p.ForecastCPU.P90, "0.99": p.ForecastCPU.P99} {
		forecastCPU.WithLabelValues(c, pool, q).Set(v)
	}
	for q, v := range map[string]float64{"0.5": p.ForecastMemory.P50, "0.9": p.ForecastMemory.P90, "0.99": p.ForecastMemory.P99} {
		forecastMemory.WithLabelValues(c, pool, q).Set(v)
	}
	placeholderCPU.WithLabelValues(c, pool).Set(float64(p.Placeholders.CPUMillis))
	placeholderMemory.WithLabelValues(c, pool).Set(float64(p.Placeholders.MemoryBytes))
	nodesDelta.WithLabelValues(c, pool).Set(float64(p.NodesDelta))
	for _, a := range []domain.Action{domain.ActionExpand, domain.ActionShrink, domain.ActionHold, domain.ActionNone} {
		planAction.WithLabelValues(c, pool, string(a), string(mode)).Set(b2f(a == p.Action))
	}
	plans.WithLabelValues(c, string(p.Action)).Inc()
	lead.WithLabelValues(c, pool).Set(float64(p.LeadSteps) * domain.SampleStep.Seconds())
}

func (Prometheus) Coverage(k domain.PoolKey, c domain.Coverage) {
	if c.Total > 0 {
		coverage.WithLabelValues(k.Cluster, k.Pool, string(c.Resource)).Set(c.Ratio())
	}
}

func (Prometheus) Change(k domain.PoolKey, method, result string) {
	changes.WithLabelValues(k.Cluster, k.Pool, method, result).Inc()
}

func (Prometheus) Review(k domain.PoolKey, outcome string) {
	reviews.WithLabelValues(k.Cluster, k.Pool, outcome).Inc()
}

func (Prometheus) Rollback(k domain.PoolKey) { rollbacks.WithLabelValues(k.Cluster, k.Pool).Inc() }
