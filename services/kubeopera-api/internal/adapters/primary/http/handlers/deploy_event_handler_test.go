package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

type missingAppRepo struct{ ports.AppRepository }

func (missingAppRepo) FindByID(context.Context, string, string) (*models.App, error) {
	return nil, pkgerrors.NewNotFoundError("app not found")
}

func TestDeployEventsQueryValidation(t *testing.T) {
	h := NewDeployEventHandler(services.NewAppService(missingAppRepo{}, nil, nil, nil, nil, nil, nil), zap.NewNop())
	for url, want := range map[string]int{
		"/api/v1/deploy-events?since=yesterday":                           http.StatusBadRequest,
		"/api/v1/deploy-events?limit=0":                                   http.StatusBadRequest,
		"/api/v1/deploy-events?limit=ten":                                 http.StatusBadRequest,
		"/api/v1/deploy-events?until=soon":                                http.StatusBadRequest,
		"/api/v1/deploy-events?change_type=new":                           http.StatusBadRequest,
		"/api/v1/deploy-events?page=0":                                    http.StatusBadRequest,
		"/api/v1/deploy-events?page=1&per_page=101":                       http.StatusBadRequest,
		"/api/v1/deploy-events?page=1&change_type=new_app,rollback&q=api": http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		h.List(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != want {
			t.Fatalf("%s: status %d, want %d", url, rec.Code, want)
		}
	}
}

func TestDeployEventsForUnknownAppIs404(t *testing.T) {
	h := NewDeployEventHandler(services.NewAppService(missingAppRepo{}, nil, nil, nil, nil, nil, nil), zap.NewNop())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/nope/deploy-events", nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("appId", "nope")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rc))
	rec := httptest.NewRecorder()
	h.ListForApp(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
}

// /apps/summary must not be captured by /apps/{appId}.
func TestSummaryRouteWinsOverAppID(t *testing.T) {
	hit := ""
	r := chi.NewRouter()
	r.Route("/apps", func(r chi.Router) {
		r.Get("/summary", func(http.ResponseWriter, *http.Request) { hit = "summary" })
		r.Route("/{appId}", func(r chi.Router) {
			r.Get("/", func(http.ResponseWriter, *http.Request) { hit = "app" })
		})
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/apps/summary", nil))
	if hit != "summary" {
		t.Fatalf("routed to %q", hit)
	}
}
