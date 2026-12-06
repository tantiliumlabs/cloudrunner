package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

// JWTAuth validates tokens issued by auth-service.
//
// This is the canonical source for a piece of chi middleware that's copied
// into several independent Go modules (action-agent-srv, nodes-manager,
// agent-runtime, and any future service) rather than imported: each service
// in this monorepo is its own Go module with its own isolated CI Docker
// build context, so a real cross-module import isn't available without
// either restructuring those build contexts or fetching this package over
// the network as a private module (both bigger changes than duplicating
// ~170 lines of middleware).
//
// Instead, every consuming service's copy of this file is checked in CI
// against this one via `diff` (see each service's *-ci.yml) and must match
// byte-for-byte. To change this middleware: edit this file, then run
// `scripts/sync-shared-packages.sh` from the repo root to propagate the
// change to every consumer before committing.
//
// kubeopera-api is NOT a consumer of this file — its own
// internal/infrastructure/auth/jwt.go is the original this was ported from,
// and its Claims type is used more broadly across its own codebase, so it
// stays independent rather than being folded into this sync.
//
// Tokens are verified with auth-service's public keys (EdDSA, see jwks.go,
// read from AUTH_JWKS_URL) and, during the move off the shared secret, with
// the HS256 secrets passed to NewJWTAuth.
type JWTAuth struct {
	secrets [][]byte
	jwks    *JWKS
}

// NewJWTAuth accepts a primary secret plus any additional trusted secrets
// (e.g. to accept tokens signed by a different secret during rotation).
// Empty/duplicate values are ignored.
func NewJWTAuth(secret string, trustedSecrets ...string) *JWTAuth {
	secrets := make([][]byte, 0, 1+len(trustedSecrets))
	seen := map[string]struct{}{}

	addSecret := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		secrets = append(secrets, []byte(trimmed))
	}

	addSecret(secret)
	for _, trustedSecret := range trustedSecrets {
		addSecret(trustedSecret)
	}

	return &JWTAuth{secrets: secrets, jwks: DefaultJWKS()}
}

type Claims struct {
	UserID   string
	Email    string
	Role     string
	TenantID string
	UserType string
}

func (j *JWTAuth) ValidateToken(tokenString string) (*Claims, error) {
	var lastErr error
	for _, secret := range candidateSecrets(j.secrets) {
		claims, err := validateTokenWithSecret(tokenString, secret, j.jwks)
		if err == nil {
			return claims, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("invalid token")
}

func validateTokenWithSecret(tokenString string, secret []byte, jwks *JWKS) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, jwt.MapClaims{}, Keyfunc(secret, jwks))
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("invalid token")
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, fmt.Errorf("invalid token claims")
	}

	userID := claimString(claims, "user_id")
	email := claimString(claims, "email")
	role := claimString(claims, "role")
	if role == "" {
		role = firstStringClaim(claims, "roles")
	}

	if userID == "" || email == "" {
		return nil, fmt.Errorf("missing required claims")
	}

	return &Claims{
		UserID:   userID,
		Email:    email,
		Role:     role,
		TenantID: claimString(claims, "tenant_id"),
		UserType: claimString(claims, "user_type"),
	}, nil
}

func claimString(claims jwt.MapClaims, key string) string {
	value, ok := claims[key]
	if !ok {
		return ""
	}
	stringValue, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(stringValue)
}

func firstStringClaim(claims jwt.MapClaims, key string) string {
	value, ok := claims[key]
	if !ok {
		return ""
	}
	switch typedValue := value.(type) {
	case []string:
		for _, item := range typedValue {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				return trimmed
			}
		}
	case []interface{}:
		for _, item := range typedValue {
			stringItem, ok := item.(string)
			if !ok {
				continue
			}
			if trimmed := strings.TrimSpace(stringItem); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

type claimsContextKey struct{}

// ClaimsFromContext returns the caller's validated claims, as placed there
// by RequireAuth. Returns nil, false if called outside a RequireAuth chain
// (or before this middleware started propagating claims) -- callers must
// treat that as "identity unknown", not "unauthenticated caller allowed
// through", since RequireAuth itself already rejects a request with no
// valid token before next.ServeHTTP runs.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	claims, ok := ctx.Value(claimsContextKey{}).(*Claims)
	return claims, ok
}

// RequireAuth rejects any request without a valid Bearer token. It does not
// currently restrict by role — see auth-service's RequireRole for that
// pattern if a specific operator role needs to be enforced here later.
//
// Also accepts the token via a ?token= query param as a fallback when no
// Authorization header is present. Not every consumer needs this (only
// agent-runtime's SSE stream route does, since browsers' EventSource API
// can't set custom headers), but it's harmless for consumers that don't use
// it — they simply never populate that query param.
func RequireAuth(jwtAuth *JWTAuth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if token == "" {
				http.Error(w, "missing authorization", http.StatusUnauthorized)
				return
			}

			claims, err := jwtAuth.ValidateToken(token)
			if err != nil {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}

			ctx := context.WithValue(r.Context(), claimsContextKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireNonCustomer rejects any request whose validated claims carry
// user_type "customer" -- for routes that have no tenant-scoping concept of
// their own yet and must stay platform-staff-only until they do. Must run
// after RequireAuth (reads claims RequireAuth already placed in context);
// panics via a 500 rather than silently allowing through if claims are
// missing, since that would mean this was wired without RequireAuth first.
func RequireNonCustomer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := ClaimsFromContext(r.Context())
		if !ok {
			http.Error(w, "missing authentication context", http.StatusInternalServerError)
			return
		}
		if claims.UserType == "customer" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			return parts[1]
		}
		return ""
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}
