package middleware

import (
	"net/http"
	"os"
	"strings"
)

// InternalAPIKeyAuth gates a route to trusted-caller-only access via a
// shared secret -- same shape as build-service's/cicd-gateway's identical
// APIKeyAuth (X-Api-Key header, Authorization: Bearer fallback, compared
// against an env var). Uses its own env var (INTERNAL_API_KEY) rather than
// this service's existing X-API-Key swagger-documented per-user API key
// scheme -- that's a completely different trust domain (a user's own key
// vs. a single platform-wide service-to-service secret).
//
// Deliberately fails CLOSED (503) when INTERNAL_API_KEY isn't configured,
// unlike build-service's fail-open default -- this gates an endpoint that
// creates persistent per-tenant credentials, a more sensitive operation
// than most of what that pattern otherwise guards.
func InternalAPIKeyAuth(next http.Handler) http.Handler {
	key := strings.TrimSpace(os.Getenv("INTERNAL_API_KEY"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"internal API not configured"}`))
			return
		}

		var provided string
		if v := r.Header.Get("X-Api-Key"); v != "" {
			provided = v
		} else if v := r.Header.Get("Authorization"); strings.HasPrefix(v, "Bearer ") {
			provided = strings.TrimPrefix(v, "Bearer ")
		}
		if provided != key {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
