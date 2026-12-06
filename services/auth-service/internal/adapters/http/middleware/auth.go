package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// ContextKey type for auth context keys to avoid collisions.
type ContextKey string

const (
	ContextKeyUserID ContextKey = "user_id"
	ContextKeyRoles  ContextKey = "roles"
	ContextKeyScopes ContextKey = "scopes"
)

type AuthMiddleware struct {
	tokenService  ports.TokenService
	apikeyService *apikey.Service
}

func NewAuthMiddleware(tokenService ports.TokenService, apikeyService *apikey.Service) *AuthMiddleware {
	return &AuthMiddleware{
		tokenService:  tokenService,
		apikeyService: apikeyService,
	}
}

func (middleware *AuthMiddleware) Authenticate(nextHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			respondError(w, http.StatusUnauthorized, "missing authorization header")
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 {
			respondError(w, http.StatusUnauthorized, "invalid authorization header")
			return
		}

		scheme, token := parts[0], parts[1]

		switch strings.ToLower(scheme) {
		case "bearer":
			claims, err := middleware.tokenService.ValidateToken(r.Context(), token)
			if err != nil {
				respondError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			ctx := context.WithValue(r.Context(), ContextKeyUserID, claims.UserID.String())
			ctx = context.WithValue(ctx, ContextKeyRoles, claims.Roles)
			nextHandler.ServeHTTP(w, r.WithContext(ctx))

		case "apikey":
			key, err := middleware.apikeyService.ValidateAPIKey(r.Context(), token)
			if err != nil {
				respondError(w, http.StatusUnauthorized, "invalid API key")
				return
			}
			ctx := context.WithValue(r.Context(), ContextKeyUserID, key.UserID.String())
			ctx = context.WithValue(ctx, ContextKeyScopes, key.Scopes)
			nextHandler.ServeHTTP(w, r.WithContext(ctx))

		default:
			respondError(w, http.StatusUnauthorized, "unsupported authorization scheme")
			return
		}
	})
}

func (middleware *AuthMiddleware) RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(nextHandler http.Handler) http.Handler {
		return http.HandlerFunc(func(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
			// API-key authenticated requests populate ContextKeyScopes, never
			// ContextKeyRoles, so treat that case as unauthorized rather than
			// panicking on a failed type assertion.
			userRoles, ok := httpRequest.Context().Value(ContextKeyRoles).([]string)
			if !ok {
				respondError(httpResponseWriter, http.StatusForbidden, "insufficient permissions")
				return
			}

			hasRole := false
			for _, required := range roles {
				for _, userRole := range userRoles {
					if userRole == required {
						hasRole = true
						break
					}
				}
				if hasRole {
					break
				}
			}

			if !hasRole {
				respondError(httpResponseWriter, http.StatusForbidden, "insufficient permissions")
				return
			}

			nextHandler.ServeHTTP(httpResponseWriter, httpRequest)
		})
	}
}
