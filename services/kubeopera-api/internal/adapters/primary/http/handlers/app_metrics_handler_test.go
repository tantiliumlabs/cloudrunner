package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type liveFake struct{ called bool }

func (l *liveFake) AppLiveMetrics(context.Context, *models.App) (*models.Metrics, error) {
	l.called = true
	return &models.Metrics{Available: true}, nil
}

// Live metrics read Prometheus for the app's namespace, so another tenant's
// (or a missing) app must stop at the lookup.
func TestGetMetricsChecksTheAppBeforeQuerying(t *testing.T) {
	live := &liveFake{}
	h := NewAppHandler(services.NewAppService(missingAppRepo{}, nil, nil, nil, nil, nil, nil), nil, nil, nil, zap.NewNop()).
		WithLiveMetrics(live)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/someone-elses/metrics", nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("appId", "someone-elses")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rc))
	rec := httptest.NewRecorder()
	h.GetMetrics(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
	if live.called {
		t.Fatal("queried metrics for an app the caller can't see")
	}
}
