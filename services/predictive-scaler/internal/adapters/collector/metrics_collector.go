// Package collector periodically polls Prometheus for per-workload resource
// usage and feeds it into the forecasting pipeline, so predictor.metric_series
// fills automatically instead of relying solely on the manual POST /metrics
// ingestion endpoint.
package collector

import (
	"context"
	"log"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/prometheus"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
)

// ingester is the subset of ForecastingService this collector depends on.
type ingester interface {
	IngestMetrics(ctx context.Context, pts []domain.MetricSeries) error
}

// Collector polls Prometheus for per-workload (namespace + workload) CPU and
// memory usage as a percentage of each workload's resource limits, using the
// namespace_workload_pod:kube_pod_owner:relabel recording rule that
// kube-prometheus-stack ships by default to join pods to their owning
// Deployment. Request-rate metrics (the third metric type MetricSeries
// supports) have no generic cluster-level Prometheus signal and are left to
// the manual ingestion endpoint for app-instrumented callers.
type Collector struct {
	prom      *prometheus.Client
	ingester  ingester
	clusterID string
	interval  time.Duration
}

func New(promBaseURL, clusterID string, interval time.Duration, ingester ingester) *Collector {
	return &Collector{
		prom:      prometheus.NewClient(promBaseURL),
		ingester:  ingester,
		clusterID: clusterID,
		interval:  interval,
	}
}

const (
	cpuUsagePctQuery = `100 * sum by (namespace, workload) (
  rate(container_cpu_usage_seconds_total{container!="", container!="POD"}[5m])
  * on(namespace, pod) group_left(workload, workload_type)
  namespace_workload_pod:kube_pod_owner:relabel{workload_type="deployment"}
)
/ sum by (namespace, workload) (
  kube_pod_container_resource_limits{resource="cpu"}
  * on(namespace, pod) group_left(workload, workload_type)
  namespace_workload_pod:kube_pod_owner:relabel{workload_type="deployment"}
)`

	memUsagePctQuery = `100 * sum by (namespace, workload) (
  container_memory_working_set_bytes{container!="", container!="POD"}
  * on(namespace, pod) group_left(workload, workload_type)
  namespace_workload_pod:kube_pod_owner:relabel{workload_type="deployment"}
)
/ sum by (namespace, workload) (
  kube_pod_container_resource_limits{resource="memory"}
  * on(namespace, pod) group_left(workload, workload_type)
  namespace_workload_pod:kube_pod_owner:relabel{workload_type="deployment"}
)`
)

// Run blocks, polling on Collector's interval until ctx is cancelled.
func (c *Collector) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	c.collectOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.collectOnce(ctx)
		}
	}
}

func (c *Collector) collectOnce(ctx context.Context) {
	now := time.Now().UTC()
	var pts []domain.MetricSeries

	pts = append(pts, c.queryMetric(ctx, "cpu_usage_pct", cpuUsagePctQuery, now)...)
	pts = append(pts, c.queryMetric(ctx, "memory_usage_pct", memUsagePctQuery, now)...)

	if len(pts) == 0 {
		return
	}
	if err := c.ingester.IngestMetrics(ctx, pts); err != nil {
		log.Printf("[collector] ingest error: %v", err)
		return
	}
	log.Printf("[collector] ingested %d metric points from Prometheus", len(pts))
}

func (c *Collector) queryMetric(ctx context.Context, metric, query string, ts time.Time) []domain.MetricSeries {
	samples, err := c.prom.QueryInstant(ctx, query)
	if err != nil {
		log.Printf("[collector] prometheus query for %s failed: %v", metric, err)
		return nil
	}

	pts := make([]domain.MetricSeries, 0, len(samples))
	for _, s := range samples {
		namespace := s.Labels["namespace"]
		workload := s.Labels["workload"]
		if namespace == "" || workload == "" {
			continue
		}
		pts = append(pts, domain.MetricSeries{
			ClusterID: c.clusterID,
			Namespace: namespace,
			Workload:  workload,
			Metric:    metric,
			Value:     s.Value,
			Timestamp: ts,
		})
	}
	return pts
}
