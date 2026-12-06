package handlers

import (
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type IntrospectHandler struct {
	tokenService ports.TokenService
}

func NewIntrospectHandler(tokenService ports.TokenService) *IntrospectHandler {
	return &IntrospectHandler{tokenService: tokenService}
}

type IntrospectResponse struct {
	Active   bool     `json:"active"`
	UserID   string   `json:"user_id,omitempty"`
	Email    string   `json:"email,omitempty"`
	Roles    []string `json:"roles,omitempty"`
	TenantID string   `json:"tenant_id,omitempty"`
	UserType string   `json:"user_type,omitempty"`
}

// Introspect godoc
// @Summary Introspect a token
// @Description Validate the Bearer token's signature and return its claims.
// @Description For other services (e.g. the frontend's server-side API
// @Description routes) that need to verify a token without holding
// @Description auth-service's signing secret themselves.
// @Tags Auth
// @Security BearerAuth
// @Produce json
// @Success 200 {object} IntrospectResponse "Token is valid"
// @Failure 401 {object} IntrospectResponse "Token is missing or invalid"
// @Router /auth/introspect [get]
func (handler *IntrospectHandler) Introspect(w http.ResponseWriter, r *http.Request) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		respondJSON(w, http.StatusUnauthorized, IntrospectResponse{Active: false})
		return
	}

	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		respondJSON(w, http.StatusUnauthorized, IntrospectResponse{Active: false})
		return
	}

	claims, err := handler.tokenService.ValidateToken(r.Context(), parts[1])
	if err != nil {
		respondJSON(w, http.StatusUnauthorized, IntrospectResponse{Active: false})
		return
	}

	respondJSON(w, http.StatusOK, IntrospectResponse{
		Active:   true,
		UserID:   claims.UserID.String(),
		Email:    claims.Email,
		Roles:    claims.Roles,
		TenantID: claims.TenantID,
		UserType: claims.UserType,
	})
}
