package handlers

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// Helper functions with proper error handling

func respondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		// Headers already written; cannot send error response
		_ = err
	}
}

func respondError(w http.ResponseWriter, status int, message string) {
	respondJSON(w, status, ErrorResponse{
		Error:   http.StatusText(status),
		Message: message,
	})
}

// hasRole reports whether required appears among roles.
func hasRole(roles []string, required string) bool {
	for _, role := range roles {
		if role == required {
			return true
		}
	}
	return false
}

// respondDomainError handles domain-level errors with proper mapping
func respondDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ports.ErrUserNotFound),
		errors.Is(err, ports.ErrSessionNotFound),
		errors.Is(err, ports.ErrAPIKeyNotFound),
		errors.Is(err, ports.ErrRoleNotFound),
		errors.Is(err, ports.ErrAppNotFound),
		errors.Is(err, ports.ErrCloudNotFound),
		errors.Is(err, ports.ErrTenantNotFound):
		respondError(w, http.StatusNotFound, err.Error())

	case errors.Is(err, ports.ErrAlreadyExists):
		respondError(w, http.StatusConflict, err.Error())

	case errors.Is(err, ports.ErrInvalidToken),
		errors.Is(err, ports.ErrTokenExpired),
		errors.Is(err, ports.ErrTokenRevoked):
		respondError(w, http.StatusUnauthorized, err.Error())

	default:
		respondError(w, http.StatusInternalServerError, "An error occurred")
	}
}
