package handler

import (
	"net/http"
	"os"
	"strings"
)

// APIKeyAuth validates requests against the API_KEY env var.
// Requests must carry either:
//   - Header:  Authorization: Bearer <key>
//   - Header:  X-Api-Key: <key>
//
// When API_KEY is unset the middleware is disabled (useful for local dev).
func APIKeyAuth(next http.Handler) http.Handler {
	key := strings.TrimSpace(os.Getenv("API_KEY"))
	if key == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// X-Api-Key is checked first: it's the deliberate, service-specific
		// credential for this API-key-only service. Authorization: Bearer is
		// only a fallback for callers with no other way to send it -- it must
		// not take precedence, since callers routinely carry an unrelated
		// user JWT in that same header for other, JWT-authenticated services.
		var provided string
		if v := r.Header.Get("X-Api-Key"); v != "" {
			provided = v
		} else if v := r.Header.Get("Authorization"); strings.HasPrefix(v, "Bearer ") {
			provided = strings.TrimPrefix(v, "Bearer ")
		}
		if provided != key {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
