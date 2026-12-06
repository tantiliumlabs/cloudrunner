package middleware

import (
	"encoding/json"
	"net/http"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type MTLSMiddleware struct {
	cryptoService ports.CryptoService
}

func NewMTLSMiddleware(cryptoService ports.CryptoService) *MTLSMiddleware {
	return &MTLSMiddleware{cryptoService: cryptoService}
}

func (middleware *MTLSMiddleware) VerifyClientCert(nextHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
		if httpRequest.TLS == nil || len(httpRequest.TLS.PeerCertificates) == 0 {
			respondError(httpResponseWriter, http.StatusUnauthorized, "client certificate required")
			return
		}

		cert := httpRequest.TLS.PeerCertificates[0]

		// Verify certificate
		valid, err := middleware.cryptoService.VerifyCertificate(httpRequest.Context(), cert.Raw)
		if err != nil || !valid {
			respondError(httpResponseWriter, http.StatusUnauthorized, "invalid client certificate")
			return
		}

		nextHandler.ServeHTTP(httpResponseWriter, httpRequest)
	})
}

// Utility functions
func respondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func respondError(w http.ResponseWriter, status int, message string) {
	respondJSON(w, status, map[string]string{
		"error":   http.StatusText(status),
		"message": message,
	})
}
