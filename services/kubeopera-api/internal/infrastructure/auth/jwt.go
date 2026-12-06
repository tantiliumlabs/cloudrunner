package auth

import (
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type JWTAuth struct {
	secret     []byte
	secrets    [][]byte
	expiration time.Duration
}

func NewJWTAuth(secret string, trustedSecrets ...string) *JWTAuth {
	secrets := make([][]byte, 0, 1+len(trustedSecrets))
	seen := map[string]struct{}{}

	addSecret := func(value string) {
		trimmedValue := strings.TrimSpace(value)
		if trimmedValue == "" {
			return
		}
		if _, exists := seen[trimmedValue]; exists {
			return
		}
		seen[trimmedValue] = struct{}{}
		secrets = append(secrets, []byte(trimmedValue))
	}

	addSecret(secret)
	for _, trustedSecret := range trustedSecrets {
		addSecret(trustedSecret)
	}

	return &JWTAuth{
		secret:     []byte(strings.TrimSpace(secret)),
		secrets:    secrets,
		expiration: 24 * time.Hour,
	}
}

type Claims struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
	UserType string `json:"user_type"`
	// Roles is every role the token carries (auth-service's "roles"
	// claim); Role is only the first of them, kept for older callers.
	Roles []string `json:"roles,omitempty"`
	// Permissions is auth-service's "permissions" claim: every
	// "resource:action" grant of the user's roles (Settings -> Permissions).
	Permissions []string `json:"permissions,omitempty"`
	jwt.RegisteredClaims
}

func (j *JWTAuth) ValidateToken(tokenString string) (*Claims, error) {
	var lastErr error

	for _, secret := range candidateSecrets(j.secrets) {
		claims, err := validateTokenWithSecret(tokenString, secret)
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

func validateTokenWithSecret(tokenString string, secret []byte) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, jwt.MapClaims{}, Keyfunc(secret, DefaultJWKS()))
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
	tenantID := claimString(claims, "tenant_id")
	userType := claimString(claims, "user_type")

	if userID == "" || email == "" {
		return nil, fmt.Errorf("missing required claims")
	}

	roles := stringListClaim(claims, "roles")
	if len(roles) == 0 && role != "" {
		roles = []string{role}
	}

	return &Claims{
		UserID:   userID,
		Email:    email,
		Role:     role,
		TenantID: tenantID,
		UserType: userType,
		Roles:    roles,

		Permissions: stringListClaim(claims, "permissions"),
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
			if trimmedItem := strings.TrimSpace(item); trimmedItem != "" {
				return trimmedItem
			}
		}
	case []interface{}:
		for _, item := range typedValue {
			stringItem, ok := item.(string)
			if !ok {
				continue
			}
			if trimmedItem := strings.TrimSpace(stringItem); trimmedItem != "" {
				return trimmedItem
			}
		}
	}

	return ""
}

// stringListClaim returns every non-empty string in an array claim.
func stringListClaim(claims jwt.MapClaims, key string) []string {
	var out []string
	switch typedValue := claims[key].(type) {
	case []string:
		for _, item := range typedValue {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	case []interface{}:
		for _, item := range typedValue {
			if stringItem, ok := item.(string); ok && strings.TrimSpace(stringItem) != "" {
				out = append(out, strings.TrimSpace(stringItem))
			}
		}
	}
	return out
}
