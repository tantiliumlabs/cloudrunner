package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

func newPipelineProxy(t *testing.T, upstream http.HandlerFunc) http.Handler {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	h := NewPipelineHandler(srv.URL, "cicd-key", "", "", nil, nil, zap.NewNop())
	r := chi.NewRouter()
	r.Use(middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret)))
	r.Get("/pipelines", h.ListPipelines)
	r.Post("/pipelines", h.CreatePipeline)
	r.Patch("/pipelines/{id}", h.UpdatePipeline)
	r.Delete("/pipelines/{id}", h.DeletePipeline)
	return r
}

func TestPipelines_PlatformScopeOnlyForSuperAdmins(t *testing.T) {
	var query string
	proxy := newPipelineProxy(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("tenant_id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})

	for _, tc := range []struct {
		claims jwt.MapClaims
		want   string
	}{
		{jwt.MapClaims{"user_type": "super_admin"}, "platform"},
		{jwt.MapClaims{"user_type": "customer", "tenant_id": "tenant-a"}, "tenant-a"},
	} {
		query = ""
		req := httptest.NewRequest("GET", "/pipelines?scope=platform", nil)
		req.Header.Set("Authorization", "Bearer "+token(t, tc.claims))
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || query != tc.want {
			t.Fatalf("%v: status %d, upstream tenant %q, want %q", tc.claims["user_type"], rec.Code, query, tc.want)
		}
	}
}

func TestPipelines_PlatformDefinitionsAreReadOnly(t *testing.T) {
	called := false
	proxy := newPipelineProxy(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	for _, m := range []struct{ method, path string }{
		{"POST", "/pipelines?scope=platform"},
		{"PATCH", "/pipelines/p1?scope=platform"},
		{"DELETE", "/pipelines/p1?scope=platform"},
	} {
		req := httptest.NewRequest(m.method, m.path, strings.NewReader(`{"name":"x"}`))
		req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "super_admin"}))
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "pipelines.yaml") {
			t.Fatalf("%s %s: %d %s", m.method, m.path, rec.Code, rec.Body.String())
		}
	}
	if called {
		t.Fatal("a platform definition change must not reach cicd-gateway")
	}
}

// Platform CI/CD has more pipelines than cicd-gateway's default page of 20,
// so the page size has to reach it, while tenant_id stays server-set.
func TestPipelines_ListForwardsPaging(t *testing.T) {
	var got string
	proxy := newPipelineProxy(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pipelines":[]}`))
	})
	req := httptest.NewRequest("GET", "/pipelines?scope=platform&limit=100&page=2&include=latest_run&tenant_id=someone-else", nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "super_admin"}))
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || got != "include=latest_run&limit=100&page=2&tenant_id=platform" {
		t.Fatalf("status %d, upstream query %q", rec.Code, got)
	}
}
