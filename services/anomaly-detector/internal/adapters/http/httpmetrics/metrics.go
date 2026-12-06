// Package httpmetrics is the canonical source for a small, generic Prometheus
// HTTP-metrics recorder (KUB-39) copied into every service that serves its
// own chi-routed HTTP API, the same way pkg/authmiddleware is copied rather
// than imported: each service in this monorepo is its own Go module with its
// own isolated CI Docker build context, so a real cross-module import isn't
// available without a bigger infra change than duplicating this file.
//
// Every consuming service's copy of this file is checked in CI against this
// one via `diff` and must match byte-for-byte. To change it: edit this file,
// then run `scripts/sync-shared-packages.sh` from the repo root to propagate
// the change to every consumer before committing.
//
// kubeopera-api is NOT a consumer -- its own
// internal/adapters/secondary/prometheus/metrics.go is the original this was
// generalized from, but it also records business-specific metrics
// (app_deployments_total, canary promotions) beyond generic HTTP request
// metrics, so it stays independent rather than being folded into this sync.
package httpmetrics

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics records per-request Prometheus metrics for an HTTP service.
type Metrics struct {
	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
}

var (
	once     sync.Once
	instance *Metrics
)

// New returns the process-wide HTTP metrics recorder, registering it with
// the default Prometheus registry on first call. Safe to call more than
// once -- every call after the first returns the same recorder rather than
// panicking on a duplicate registration. This matters in practice: a
// service's own test suite commonly constructs its router (and therefore
// calls New()) once per test case, all within the same test binary/process.
func New() *Metrics {
	once.Do(func() {
		instance = &Metrics{
			requestsTotal: prometheus.NewCounterVec(
				prometheus.CounterOpts{
					Name: "http_requests_total",
					Help: "Total number of HTTP requests",
				},
				[]string{"method", "path", "status"},
			),
			requestDuration: prometheus.NewHistogramVec(
				prometheus.HistogramOpts{
					Name: "http_request_duration_seconds",
					Help: "HTTP request duration in seconds",
				},
				[]string{"method", "path"},
			),
		}
		prometheus.MustRegister(instance.requestsTotal, instance.requestDuration)
	})
	return instance
}

// RecordRequest records one completed request's status and duration.
func (m *Metrics) RecordRequest(method, path string, status int, duration float64) {
	statusCode := strconv.Itoa(status)
	m.requestsTotal.WithLabelValues(method, path, statusCode).Inc()
	m.requestDuration.WithLabelValues(method, path).Observe(duration)
}

// Middleware wraps a chi router, recording the real response status/duration
// of every request that passes through it.
func Middleware(m *Metrics) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := chimiddleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			duration := time.Since(start).Seconds()
			status := ww.Status()
			if status == 0 {
				// WriteHeader was never called explicitly -- an implicit 200,
				// same as net/http's own default.
				status = http.StatusOK
			}
			m.RecordRequest(r.Method, r.URL.Path, status, duration)
		})
	}
}

// Handler exposes the registered metrics in Prometheus text format, to be
// mounted at GET /metrics.
func Handler() http.Handler {
	return promhttp.Handler()
}
