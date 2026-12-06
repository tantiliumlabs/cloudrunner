package handlers

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// apiKeyAuth returns a middleware that validates the X-API-Key header or an
// Authorization: Bearer <token> header against the API_KEY environment
// variable — the same shared-secret pattern already used by cicd-gateway,
// security-api, security-collector, and security-cron. If API_KEY is not
// set the middleware is disabled — a startup warning is logged.
//
// cache-service is called service-to-service (e.g. auth-service's rate
// limiting goes through it), not by end users, so a shared secret rather
// than per-user JWT auth is the right fit here.
func apiKeyAuth(next http.Handler) http.Handler {
	expected := strings.TrimSpace(os.Getenv("API_KEY"))
	if expected == "" {
		slog.Warn("API_KEY env var is not set; authentication is DISABLED — set it in production")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expected == "" {
			next.ServeHTTP(w, r)
			return
		}
		key := extractBearerOrAPIKey(r)
		if subtle.ConstantTimeCompare([]byte(key), []byte(expected)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func extractBearerOrAPIKey(r *http.Request) string {
	if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" {
		return key
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	return ""
}
