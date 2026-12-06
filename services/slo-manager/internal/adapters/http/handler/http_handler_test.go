package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/services"
)

const secret = "test-secret"

func token(t *testing.T, userType string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "user_type": userType, "tenant_id": "t1", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOnlyPlatformStaffReachSLOs(t *testing.T) {
	// A nil repository is never reached: auth refuses first.
	router := NewRouter(services.NewSLOService(nil, nil), authmiddleware.NewJWTConfig(secret), nil)
	cases := []struct {
		auth string
		want int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer junk", http.StatusUnauthorized},
		{"Bearer " + token(t, "customer"), http.StatusForbidden},
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, c := range cases {
			req := httptest.NewRequest(method, "/api/v1/slos/", nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s with %q: got %d, want %d", method, c.auth, rec.Code, c.want)
			}
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
}
