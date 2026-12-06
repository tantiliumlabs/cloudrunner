package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
)

func passthroughHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func signToken(t *testing.T, secret string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("failed to sign test token: %v", err)
	}
	return signed
}

func TestJWTAuth_MissingToken_Returns401(t *testing.T) {
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
}

func TestJWTAuth_InvalidSignature_Returns401(t *testing.T) {
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	token := signToken(t, "wrong-secret", jwt.MapClaims{
		"user_id": "u1",
		"email":   "u1@example.com",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
}

func TestJWTAuth_ValidToken_PassesThrough(t *testing.T) {
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	token := signToken(t, "test-secret", jwt.MapClaims{
		"user_id": "u1",
		"email":   "u1@example.com",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recorder.Code)
	}
}

func TestJWTAuth_QueryParamToken_PassesThrough(t *testing.T) {
	// EventSource can't set custom headers, so the run-detail SSE stream
	// authenticates via ?token= instead.
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	token := signToken(t, "test-secret", jwt.MapClaims{
		"user_id": "u1",
		"email":   "u1@example.com",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/abc/stream?token="+token, nil)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recorder.Code)
	}
}

func TestJWTAuth_InvalidQueryParamToken_Returns401(t *testing.T) {
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/abc/stream?token=garbage", nil)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
}

func TestJWTAuth_ServiceToken_PassesThrough(t *testing.T) {
	// agent-runtime's own ServiceTokenIssuer mints tokens with no tenant_id
	// and role "service" -- confirm RequireAuth accepts that shape too,
	// since other agent-runtime instances or ops tooling may call this API
	// the same way agent-runtime calls its own downstream services.
	jwtAuth := authMiddleware.NewJWTAuth("test-secret")
	handler := authMiddleware.RequireAuth(jwtAuth)(passthroughHandler())

	token := signToken(t, "test-secret", jwt.MapClaims{
		"user_id":   "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime",
		"email":     "agent-runtime@system.internal",
		"role":      "service",
		"user_type": "service",
		"exp":       time.Now().Add(time.Hour).Unix(),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recorder.Code)
	}
}
