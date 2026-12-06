package authmiddleware

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type ctxKey string

const (
	ctxKeyUserID   ctxKey = "user_id"
	ctxKeyEmail    ctxKey = "user_email"
	ctxKeyTenantID ctxKey = "tenant_id"
	ctxKeyUserType ctxKey = "user_type"
)

type JWTConfig struct {
	Secrets [][]byte
}

func NewJWTConfig(primary string, extras ...string) *JWTConfig {
	seen := map[string]struct{}{}
	var secrets [][]byte
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		secrets = append(secrets, []byte(s))
	}
	add(primary)
	for _, e := range extras {
		add(e)
	}
	return &JWTConfig{Secrets: secrets}
}

func JWTMiddleware(cfg *JWTConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				http.Error(w, `{"error":"Unauthorized","message":"missing bearer token","code":401}`, http.StatusUnauthorized)
				return
			}

			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
			claims, err := validateToken(tokenStr, cfg.Secrets)
			if err != nil {
				http.Error(w, `{"error":"Unauthorized","message":"invalid token","code":401}`, http.StatusUnauthorized)
				return
			}

			ctx := r.Context()
			ctx = context.WithValue(ctx, ctxKeyUserID, claims["user_id"])
			ctx = context.WithValue(ctx, ctxKeyEmail, claims["email"])
			ctx = context.WithValue(ctx, ctxKeyTenantID, claims["tenant_id"])
			ctx = context.WithValue(ctx, ctxKeyUserType, claims["user_type"])
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func validateToken(tokenStr string, secrets [][]byte) (jwt.MapClaims, error) {
	for _, secret := range candidateSecrets(secrets) {
		token, err := jwt.Parse(tokenStr, Keyfunc(secret, DefaultJWKS()))
		if err == nil && token.Valid {
			if claims, ok := token.Claims.(jwt.MapClaims); ok {
				return claims, nil
			}
		}
	}
	return nil, fmt.Errorf("invalid token")
}

func GetTenantID(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyTenantID).(string)
	return v
}

func GetUserType(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUserType).(string)
	return v
}

func GetUserID(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUserID).(string)
	return v
}

func IsSuperAdmin(ctx context.Context) bool {
	return GetUserType(ctx) == "super_admin"
}

func GetEmail(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyEmail).(string)
	return v
}
