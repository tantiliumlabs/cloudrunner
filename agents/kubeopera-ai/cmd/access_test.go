package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/adapters/http/middleware"
)

// The API reports on the platform and its calls cost money, so a tenant's
// login is refused; the model has no kubectl endpoint for anyone.
func TestTenantsAreRefused(t *testing.T) {
	h := newAgent(nil, "kubeopera-core", "", nil).router(authMiddleware.NewJWTAuth("test-secret"))
	call := func(method, path, userType string) int {
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id": "u1", "email": "u1@example.com", "user_type": userType, "exp": time.Now().Add(time.Hour).Unix(),
		}).SignedString([]byte("test-secret"))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, c := range []struct {
		method, path, user string
		want               int
	}{
		{http.MethodGet, "/api/v1/status", "customer", http.StatusForbidden},
		{http.MethodPost, "/api/v1/analyze/health", "customer", http.StatusForbidden},
		{http.MethodGet, "/api/v1/status", "service", http.StatusOK},
		{http.MethodPost, "/api/v1/troubleshoot", "service", http.StatusNotFound},
	} {
		if got := call(c.method, c.path, c.user); got != c.want {
			t.Errorf("%s %s as %s: %d, want %d", c.method, c.path, c.user, got, c.want)
		}
	}
}
