package middleware

import (
	"net/http"
	"time"

	chimiddleware "github.com/go-chi/chi/v5/middleware"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/prometheus"
)

// MetricsMiddleware records real per-request status codes. Previously this
// hardcoded 200 regardless of what the handler actually returned, which made
// http_requests_total{status=~"5.."} (error-rate queries) structurally
// always empty -- not "no errors happened", but "no request was ever
// recorded as anything but success".
func MetricsMiddleware(metricsService *prometheus.MetricsService) func(next http.Handler) http.Handler {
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
			metricsService.RecordRequest(r.Method, r.URL.Path, status, duration)
		})
	}
}
