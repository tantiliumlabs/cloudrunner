package prometheus

import (
	"context"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type MetricsService struct {
	requestsTotal    *prometheus.CounterVec
	requestDuration  *prometheus.HistogramVec
	deploymentsTotal *prometheus.CounterVec
}

func NewMetricsService() *MetricsService {
	return &MetricsService{
		requestsTotal: promauto.NewCounterVec(
			prometheus.CounterOpts{
				Name: "http_requests_total",
				Help: "Total number of HTTP requests",
			},
			[]string{"method", "path", "status"},
		),
		requestDuration: promauto.NewHistogramVec(
			prometheus.HistogramOpts{
				Name: "http_request_duration_seconds",
				Help: "HTTP request duration in seconds",
			},
			[]string{"method", "path"},
		),
		deploymentsTotal: promauto.NewCounterVec(
			prometheus.CounterOpts{
				Name: "app_deployments_total",
				Help: "Total number of app deployments",
			},
			[]string{"app_id", "strategy", "success"},
		),
	}
}

// RequestsTotalFor returns the counter for a specific method/path/status
// label combination, for tests to inspect via testutil.ToFloat64.
func (m *MetricsService) RequestsTotalFor(method, path, status string) prometheus.Counter {
	return m.requestsTotal.WithLabelValues(method, path, status)
}

func (m *MetricsService) RecordRequest(method, path string, status int, duration float64) {
	statusCode := strconv.Itoa(status)
	m.requestsTotal.WithLabelValues(method, path, statusCode).Inc()
	m.requestDuration.WithLabelValues(method, path).Observe(duration)
}

func (m *MetricsService) RecordDeployment(appID string, strategy string, success bool) {
	successLabel := "false"
	if success {
		successLabel = "true"
	}
	m.deploymentsTotal.WithLabelValues(appID, strategy, successLabel).Inc()
}

// RecordCanaryPromotion increments a counter for canary promotion events.
func (m *MetricsService) RecordCanaryPromotion(appID string, stage int) {
	// Reuse deploymentsTotal with a synthetic strategy label for simplicity.
	m.deploymentsTotal.WithLabelValues(appID, "canary_promotion_stage_"+strconv.Itoa(stage), "true").Inc()
}

// GetMetrics has no time-series backend: it answers zeros marked unavailable.
// With PROMETHEUS_URL set, the app Metrics tab is served by
// MonitoringMetricsService.AppLiveMetrics instead.
func (m *MetricsService) GetMetrics(ctx context.Context, appID string) (*models.Metrics, error) {
	_ = ctx
	now := time.Now()
	return &models.Metrics{
		Timestamp: now,
		Reason:    "Metrics aren't set up for this platform.",
		CPU: models.MetricData{
			Current: 0,
			Average: 0,
			Max:     0,
		},
		Memory: models.MetricData{
			Current: 0,
			Average: 0,
			Max:     0,
		},
		Requests: models.RequestMetrics{
			Total:   0,
			Success: 0,
			Failure: 0,
			Rate:    0,
		},
		Errors: models.ErrorMetrics{
			Total: 0,
			Rate:  0,
		},
		Latency: models.LatencyMetrics{
			P50: 0,
			P90: 0,
			P95: 0,
			P99: 0,
		},
	}, nil
}
