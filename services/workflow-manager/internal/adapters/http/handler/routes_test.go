package handler

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Auth runs before any service is touched, so nil services are fine here.
func newTestRouter(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("API_KEY", "k")
	r := chi.NewRouter()
	RegisterRoutes(r, Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return r
}

func TestRoutes_Auth(t *testing.T) {
	r := newTestRouter(t)
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		want    int
	}{
		{"health is open", "GET", "/health", nil, http.StatusOK},
		{"no api key", "GET", "/api/v1/workflows", nil, http.StatusUnauthorized},
		{"wrong api key", "GET", "/api/v1/workflows", map[string]string{"X-Api-Key": "nope"}, http.StatusUnauthorized},
		{"no tenant, not admin", "GET", "/api/v1/workflows", map[string]string{"X-Api-Key": "k"}, http.StatusForbidden},
		{"grants are admin only", "GET", "/api/v1/access-grants", map[string]string{"X-Api-Key": "k", HeaderTenantID: "t1"}, http.StatusForbidden},
		{"ML routes need the API key", "GET", "/api/v1/models", nil, http.StatusUnauthorized},
		{"ML disabled answers 503", "GET", "/api/v1/ml-pipelines", map[string]string{"X-Api-Key": "k", HeaderTenantID: "t1"}, http.StatusServiceUnavailable},
		{"inference auth without serving denies", "GET", "/internal/v1/inference-auth", map[string]string{"Authorization": "Bearer x"}, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestRequireAPIKey_FailsClosedWithoutKey(t *testing.T) {
	t.Setenv("API_KEY", "")
	h := RequireAPIKey(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Api-Key", "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
