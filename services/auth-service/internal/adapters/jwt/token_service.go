package jwt

import (
	"context"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type TokenService struct {
	accessSecret  []byte
	refreshSecret []byte
	accessTTL     time.Duration
	refreshTTL    time.Duration

	// keys, when set, verifies EdDSA access tokens; with signEdDSA it also
	// signs them. Refresh tokens stay HS256 with refreshSecret: only
	// auth-service ever reads them.
	keys      *SigningKeys
	signEdDSA bool
	issuer    string
}

// Option configures a TokenService.
type Option func(*TokenService)

// WithSigningKeys verifies EdDSA access tokens with keys and, when sign is
// true, issues access tokens signed with keys (header kid, claim iss)
// instead of with the shared HS256 secret. HS256 access tokens are still
// accepted, so tokens issued before the switch keep working until they
// expire.
func WithSigningKeys(keys *SigningKeys, sign bool, issuer string) Option {
	return func(t *TokenService) {
		t.keys, t.signEdDSA, t.issuer = keys, sign && keys != nil, issuer
	}
}

func NewTokenService(accessSecret, refreshSecret string, accessTTL, refreshTTL time.Duration, opts ...Option) ports.TokenService {
	t := &TokenService{
		accessSecret:  []byte(accessSecret),
		refreshSecret: []byte(refreshSecret),
		accessTTL:     accessTTL,
		refreshTTL:    refreshTTL,
	}
	for _, o := range opts {
		o(t)
	}
	return t
}

// accessKey returns the key that verifies an access token: the shared
// secret for HS256, auth-service's public key (by kid) for EdDSA.
func (tokenService *TokenService) accessKey(jwtToken *jwt.Token) (interface{}, error) {
	switch jwtToken.Method.(type) {
	case *jwt.SigningMethodHMAC:
		return tokenService.accessSecret, nil
	case *jwt.SigningMethodEd25519:
		if tokenService.keys == nil {
			return nil, fmt.Errorf("EdDSA tokens are not enabled")
		}
		kid, _ := jwtToken.Header["kid"].(string)
		if pub, ok := tokenService.keys.PublicKey(kid); ok {
			return pub, nil
		}
		return nil, fmt.Errorf("unknown signing key %q", kid)
	default:
		return nil, fmt.Errorf("unexpected signing method: %v", jwtToken.Header["alg"])
	}
}

type AccessClaims struct {
	UserID      uuid.UUID `json:"user_id"`
	Email       string    `json:"email"`
	AppID       uuid.UUID `json:"app_id"`
	AppName     string    `json:"app_name"`
	Roles       []string  `json:"roles"`
	Permissions []string  `json:"permissions"`
	TenantID    string    `json:"tenant_id"`
	UserType    string    `json:"user_type"`
	jwt.RegisteredClaims
}

type RefreshClaims struct {
	UserID      uuid.UUID `json:"user_id"`
	Email       string    `json:"email"`
	AppID       uuid.UUID `json:"app_id"`
	AppName     string    `json:"app_name"`
	Roles       []string  `json:"roles"`
	Permissions []string  `json:"permissions"`
	TenantID    string    `json:"tenant_id"`
	UserType    string    `json:"user_type"`
	jwt.RegisteredClaims
}

func (tokenService *TokenService) GenerateAccessToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error) {
	claims := AccessClaims{
		UserID:      userID,
		Email:       email,
		AppID:       appID,
		AppName:     appName,
		Roles:       roles,
		Permissions: permissions,
		TenantID:    tenantID,
		UserType:    userType,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(tokenService.accessTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
		},
	}

	if tokenService.signEdDSA {
		claims.Issuer = tokenService.issuer
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
		token.Header["kid"] = tokenService.keys.KeyID()
		return token.SignedString(tokenService.keys.private)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(tokenService.accessSecret)
}

func (tokenService *TokenService) GenerateRefreshToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error) {
	claims := RefreshClaims{
		UserID:      userID,
		Email:       email,
		AppID:       appID,
		AppName:     appName,
		Roles:       roles,
		Permissions: permissions,
		TenantID:    tenantID,
		UserType:    userType,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(tokenService.refreshTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(tokenService.refreshSecret)
}

func (tokenService *TokenService) ValidateToken(ctx context.Context, tokenString string) (*ports.TokenClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &AccessClaims{}, tokenService.accessKey)

	if err != nil {
		return nil, err
	}

	if claims, ok := token.Claims.(*AccessClaims); ok && token.Valid {
		return &ports.TokenClaims{
			UserID:      claims.UserID,
			Email:       claims.Email,
			AppID:       claims.AppID,
			AppName:     claims.AppName,
			Roles:       claims.Roles,
			Permissions: claims.Permissions,
			TenantID:    claims.TenantID,
			UserType:    claims.UserType,
		}, nil
	}

	return nil, fmt.Errorf("invalid token")
}

func (tokenService *TokenService) RefreshAccessToken(ctx context.Context, refreshToken string) (string, string, error) {
	token, err := jwt.ParseWithClaims(refreshToken, &RefreshClaims{}, func(jwtToken *jwt.Token) (interface{}, error) {
		if _, ok := jwtToken.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", jwtToken.Header["alg"])
		}
		return tokenService.refreshSecret, nil
	})

	if err != nil {
		return "", "", err
	}

	if claims, ok := token.Claims.(*RefreshClaims); ok && token.Valid {
		accessToken, err := tokenService.GenerateAccessToken(ctx, claims.UserID, claims.Email, claims.AppID, claims.AppName, claims.Roles, claims.Permissions, claims.TenantID, claims.UserType)
		if err != nil {
			return "", "", err
		}

		newRefreshToken, err := tokenService.GenerateRefreshToken(ctx, claims.UserID, claims.Email, claims.AppID, claims.AppName, claims.Roles, claims.Permissions, claims.TenantID, claims.UserType)
		if err != nil {
			return "", "", err
		}

		return accessToken, newRefreshToken, nil
	}

	return "", "", fmt.Errorf("invalid refresh token")
}
