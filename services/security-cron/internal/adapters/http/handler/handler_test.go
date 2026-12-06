package handler_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/services"
)

func newTestRouter(t *testing.T) http.Handler {
	t.Helper()
	router := chi.NewRouter()
	h := handler.NewHTTPHandler((*services.SchedulerService)(nil), "test-cluster")
	h.RegisterRoutes(router)
	return router
}

// --- Auth middleware ---

func TestAPIKeyAuth_MissingKey_Returns401(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	req := httptest.NewRequest(http.MethodPost, "/trigger/trivy", nil)
	rec := httptest.NewRecorder()
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_WrongKey_Returns401(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	req := httptest.NewRequest(http.MethodPost, "/trigger/trivy", nil)
	req.Header.Set("X-API-Key", "wrong")
	rec := httptest.NewRecorder()
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_CorrectKey_PassesThrough(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	req := httptest.NewRequest(http.MethodPost, "/trigger/trivy", nil)
	req.Header.Set("X-API-Key", "secret-key")
	rec := httptest.NewRecorder()

	// A correct key passes auth; the trigger handler enqueues a goroutine
	// (which will panic on the nil service) and immediately returns 202/200 to
	// the HTTP layer — so we expect a non-401 synchronous response here.
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code == http.StatusUnauthorized {
		t.Fatal("expected auth to pass, got 401")
	}
}

// --- Health is always accessible ---

func TestHealth_NoAuth_Returns200(t *testing.T) {
	t.Setenv("API_KEY", "secret-key")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /health, got %d", rec.Code)
	}
}

// --- Body size limit ---

func TestIngest_OversizedBody_Returns413(t *testing.T) {
	t.Setenv("API_KEY", "k")

	oversized := bytes.Repeat([]byte("x"), 11*1024*1024)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/trivy", bytes.NewReader(oversized))
	req.Header.Set("X-API-Key", "k")
	rec := httptest.NewRecorder()
	newTestRouter(t).ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", rec.Code)
	}
}

// --- Semaphore / concurrency cap ---

func TestTrigger_SemaphoreFull_Returns429(t *testing.T) {
	t.Setenv("API_KEY", "k")

	h := handler.NewHTTPHandler((*services.SchedulerService)(nil), "test-cluster")

	// Pre-fill the semaphore so the very next request must be rejected.
	drain := h.FillSemaphore()
	defer drain()

	router := chi.NewRouter()
	h.RegisterRoutes(router)

	req := httptest.NewRequest(http.MethodPost, "/trigger/trivy", nil)
	req.Header.Set("X-API-Key", "k")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when semaphore full, got %d", rec.Code)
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
