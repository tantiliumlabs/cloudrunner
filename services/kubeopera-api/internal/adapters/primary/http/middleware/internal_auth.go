package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// InternalAPIKey guards /internal/v1/* -- service-to-service routes that
// act on a tenant's resources on a trusted caller's behalf (today:
// build-service's CI/CD deploy step) and so take tenant_id from the path
// instead of a JWT. Fails closed: with no key configured, every request is
// rejected, never let through.
func InternalAPIKey(apiKey string) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := r.Header.Get("X-Api-Key")
			if got == "" {
				got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			if apiKey == "" || subtle.ConstantTimeCompare([]byte(got), []byte(apiKey)) != 1 {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
