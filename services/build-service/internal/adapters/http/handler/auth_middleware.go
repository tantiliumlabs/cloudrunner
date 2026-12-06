package handler

import (
	"net/http"
	"os"
	"strings"
)

// APIKeyAuth gates every route in this service -- build-service is
// trusted-caller-only (kubeopera-api's BuildHandler), never called
// directly from a browser, mirroring cicd-gateway's identical middleware.
func APIKeyAuth(next http.Handler) http.Handler {
	key := strings.TrimSpace(os.Getenv("API_KEY"))
	if key == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
