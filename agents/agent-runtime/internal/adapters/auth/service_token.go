// Package auth lets agent-runtime authenticate itself to downstream
// services that require a JWT signed with the shared JWT_ACCESS_SECRET
// (action-agent-srv, kubeopera-api, anomaly-detector, slo-manager,
// incident-manager, nodes-manager). agent-runtime has no per-tenant
// context of its own today, so it mints tokens for a platform-wide
// "service" identity rather than impersonating any tenant -- the same way
// nodes-manager and the security services already operate cluster-wide.
package auth

import (
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var ErrNoServiceSecret = errors.New("AUTH_JWT_ACCESS_SECRET is not configured")

const tokenTTL = 5 * time.Minute

type ServiceTokenIssuer struct {
	secret []byte
}

func NewServiceTokenIssuer(secret string) *ServiceTokenIssuer {
	return &ServiceTokenIssuer{secret: []byte(strings.TrimSpace(secret))}
}

type serviceClaims struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
	UserType string `json:"user_type"`
	jwt.RegisteredClaims
}

// Mint returns a freshly signed, short-lived token. Returns ErrNoServiceSecret
// rather than silently sending an unsigned/empty Authorization header when no
// secret is configured -- callers should surface that as a clear error
// instead of letting the downstream service 401 unexplained.
func (i *ServiceTokenIssuer) Mint() (string, error) {
	if len(i.secret) == 0 {
		return "", ErrNoServiceSecret
	}

	now := time.Now()
	claims := serviceClaims{
		UserID:   "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime",
		Email:    "agent-runtime@system.internal",
		Role:     "service",
		UserType: "service",
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(tokenTTL)),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(i.secret)
}
