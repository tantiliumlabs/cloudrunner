package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	metricspkg "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/prometheus"
)

// NewMetricsService registers its collectors into the global Prometheus
// registry (via promauto), which panics on a second registration -- shared
// across subtests rather than constructed per-test, using distinct request
// paths per test so their counters don't interfere with each other.
var metricsService = metricspkg.NewMetricsService()

func TestMetricsMiddleware_RecordsRealStatusCode_NotAlways200(t *testing.T) {
	failingHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	wrapped := middleware.MetricsMiddleware(metricsService)(failingHandler)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected the recorder to see 500, got %d", rec.Code)
	}

	got := testutil.ToFloat64(metricsService.RequestsTotalFor(http.MethodGet, "/api/v1/apps", "500"))
	if got != 1 {
		t.Fatalf("expected http_requests_total{status=\"500\"} to be 1, got %v -- this is exactly the bug: every request used to be recorded as 200 regardless of what actually happened", got)
	}

	stillZero := testutil.ToFloat64(metricsService.RequestsTotalFor(http.MethodGet, "/api/v1/apps", "200"))
	if stillZero != 0 {
		t.Fatalf("expected http_requests_total{status=\"200\"} to still be 0 for a request that actually failed, got %v", stillZero)
	}
}

func TestMetricsMiddleware_ImplicitOK_RecordsAs200(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never calls WriteHeader explicitly -- net/http implicitly sends 200.
		_, _ = w.Write([]byte("ok"))
	})
	wrapped := middleware.MetricsMiddleware(metricsService)(okHandler)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	got := testutil.ToFloat64(metricsService.RequestsTotalFor(http.MethodGet, "/health", "200"))
	if got != 1 {
		t.Fatalf("expected an implicit 200 to be recorded as status=200, got %v", got)
	}
}
