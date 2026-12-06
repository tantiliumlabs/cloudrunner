package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func passthroughHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestAPIKeyAuth_MissingKey_Returns401(t *testing.T) {
	t.Setenv("API_KEY", "expected-secret")
	handler := apiKeyAuth(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/cache/foo", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
}

func TestAPIKeyAuth_WrongKey_Returns401(t *testing.T) {
	t.Setenv("API_KEY", "expected-secret")
	handler := apiKeyAuth(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/cache/foo", nil)
	req.Header.Set("X-API-Key", "wrong-secret")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
}

func TestAPIKeyAuth_CorrectXAPIKeyHeader_PassesThrough(t *testing.T) {
	t.Setenv("API_KEY", "expected-secret")
	handler := apiKeyAuth(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/cache/foo", nil)
	req.Header.Set("X-API-Key", "expected-secret")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recorder.Code)
	}
}

func TestAPIKeyAuth_CorrectBearerHeader_PassesThrough(t *testing.T) {
	t.Setenv("API_KEY", "expected-secret")
	handler := apiKeyAuth(passthroughHandler())

	req := httptest.NewRequest(http.MethodPost, "/cache/foo/increment", nil)
	req.Header.Set("Authorization", "Bearer expected-secret")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recorder.Code)
	}
}

func TestAPIKeyAuth_NoAPIKeyConfigured_PassesThrough(t *testing.T) {
	os.Unsetenv("API_KEY")
	handler := apiKeyAuth(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/cache/foo", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200 (auth disabled when API_KEY unset), got %d", recorder.Code)
	}
}
