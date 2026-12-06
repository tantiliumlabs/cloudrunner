package handler

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// apiKeyAuth requires the API_KEY environment variable in the X-API-Key
// header (or as an Authorization: Bearer token). This service is called only
// by other platform services, never by browsers or users.
//
// It fails closed: if API_KEY is not set, every request is refused, so a
// missing secret can never leave the API open.
func apiKeyAuth(next http.Handler) http.Handler {
	expected := strings.TrimSpace(os.Getenv("API_KEY"))
	if expected == "" {
		slog.Error("API_KEY is not set; every authenticated route will refuse requests until it is")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := extractBearerOrAPIKey(r)
		if expected == "" || subtle.ConstantTimeCompare([]byte(key), []byte(expected)) != 1 {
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
