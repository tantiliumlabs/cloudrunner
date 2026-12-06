package handler_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/services"
)

func newTestRouter(t *testing.T) http.Handler {
	t.Helper()
	router := chi.NewRouter()
	handler.RegisterRoutes(router, (*services.CollectorService)(nil))
	return router
}

func serveAndRecover(router http.Handler, rec *httptest.ResponseRecorder, req *http.Request) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
		}
	}()
	router.ServeHTTP(rec, req)
	return false
}

// --- Auth middleware ---

func TestAPIKeyAuth_MissingKey_Returns401(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	router := newTestRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", strings.NewReader(`{}`))
	req.Header.Set("X-Cluster-ID", "prod")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_CorrectKey_PassesThrough(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", strings.NewReader(`{}`))
	req.Header.Set("X-Cluster-ID", "prod")
	req.Header.Set("X-API-Key", "secret-key")
	rec := httptest.NewRecorder()

	panicked := serveAndRecover(newTestRouter(t), rec, req)
	if !panicked && rec.Code == http.StatusUnauthorized {
		t.Fatal("expected auth to pass, got 401")
	}
}

// --- Health is always accessible ---

func TestHealth_NoAuth_Returns200(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	router := newTestRouter(t)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /health, got %d", rec.Code)
	}
}

// --- ClusterID validation ---

func TestIngest_MissingClusterID_Returns400(t *testing.T) {
	t.Setenv("API_KEY", "k")

	router := newTestRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", strings.NewReader(`{}`))
	req.Header.Set("X-API-Key", "k")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing X-Cluster-ID, got %d", rec.Code)
	}
}

func TestIngest_InvalidClusterID_Returns400(t *testing.T) {
	t.Setenv("API_KEY", "k")

	router := newTestRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", strings.NewReader(`{}`))
	req.Header.Set("X-API-Key", "k")
	req.Header.Set("X-Cluster-ID", "bad/cluster!")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cluster ID, got %d", rec.Code)
	}
}

// --- Body size limit ---

func TestIngest_OversizedBody_Returns413(t *testing.T) {
	t.Setenv("API_KEY", "k")

	// Build a payload larger than 10 MiB.
	oversized := bytes.Repeat([]byte("x"), 11*1024*1024)

	router := newTestRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", bytes.NewReader(oversized))
	req.Header.Set("X-API-Key", "k")
	req.Header.Set("X-Cluster-ID", "prod")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_UnsetKey_RefusesEverything(t *testing.T) {
	t.Setenv("API_KEY", "")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", strings.NewReader(`{}`))
	req.Header.Set("X-API-Key", "")
	rec := httptest.NewRecorder()
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unset API_KEY must not open the API: got %d", rec.Code)
	}
}
