package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type ownerFake struct{ allow bool }

func (o ownerFake) verifyCloudSpaceOwnership(string, string) (int, *cloudSpaceQuota, error) {
	if o.allow {
		return http.StatusOK, nil, nil
	}
	return http.StatusForbidden, nil, errors.New("not yours")
}
func (ownerFake) respondUpstreamError(w http.ResponseWriter, status int, _ error) {
	http.Error(w, "forbidden", status)
}

func TestMonitoringRespondMapsSLOErrors(t *testing.T) {
	h := &MonitoringHandler{owner: ownerFake{allow: true}, logger: zap.NewNop()}
	cases := []struct {
		err  error
		want int
	}{
		{services.ErrSLOExists, http.StatusConflict},
		{services.ErrSLOInvalid, http.StatusBadRequest},
		{services.ErrInvalidRange, http.StatusBadRequest},
		{services.ErrSLONotFound, http.StatusNotFound},
		{services.ErrUnknownApp, http.StatusNotFound},
		{services.ErrAlertRuleExists, http.StatusConflict},
		{services.ErrAlertInvalid, http.StatusBadRequest},
		{services.ErrAlertNotFound, http.StatusNotFound},
		{services.ErrAlertTestTooSoon, http.StatusTooManyRequests},
		{services.ErrAlertTestFailed, http.StatusUnprocessableEntity},
		{errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.respond(rec, httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{}, c.err, "SLO", http.StatusOK)
		if rec.Code != c.want {
			t.Errorf("%v: got %d, want %d", c.err, rec.Code, c.want)
		}
		if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%v: content type %q", c.err, ct)
		}
	}
	rec := httptest.NewRecorder()
	h.respond(rec, httptest.NewRequest(http.MethodPost, "/", nil), map[string]string{"id": "s1"}, nil, "SLO", http.StatusCreated)
	if rec.Code != http.StatusCreated || !strings.HasPrefix(rec.Result().Header.Get("Content-Type"), "application/json") {
		t.Fatalf("created: %d %q", rec.Code, rec.Result().Header.Get("Content-Type"))
	}
}

func TestMonitoringNeedsASignedInUser(t *testing.T) {
	h := &MonitoringHandler{owner: ownerFake{allow: true}, logger: zap.NewNop()}
	r := chi.NewRouter()
	r.Get("/cloudspaces/{cloudSpaceId}/monitoring/slos", h.ListSLOs)
	r.Post("/cloudspaces/{cloudSpaceId}/monitoring/slos", h.CreateSLO)
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(m, "/cloudspaces/cs-1/monitoring/slos", strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: got %d, want 401", m, rec.Code)
		}
	}
}

func TestAlertRoutesNeedASignedInUser(t *testing.T) {
	h := &MonitoringHandler{owner: ownerFake{allow: true}, logger: zap.NewNop()}
	r := chi.NewRouter()
	r.Route("/cloudspaces/{cloudSpaceId}", h.AlertRoutes)
	routes := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes++
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, route, strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: got %d, want 401", method, route, rec.Code)
		}
		return nil
	})
	if err != nil || routes != 10 {
		t.Fatalf("%d routes, %v", routes, err)
	}
}
