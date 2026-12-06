package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestValidateTokenAcceptsLocalTokens(t *testing.T) {
	jwtAuth := NewJWTAuth("local-secret")

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "user-123", "email": "dev@example.com", "role": "developer",
		"exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("local-secret"))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	claims, err := jwtAuth.ValidateToken(token)
	if err != nil {
		t.Fatalf("ValidateToken() error = %v", err)
	}

	if claims.UserID != "user-123" {
		t.Fatalf("expected user ID user-123, got %q", claims.UserID)
	}
	if claims.Email != "dev@example.com" {
		t.Fatalf("expected email dev@example.com, got %q", claims.Email)
	}
	if claims.Role != "developer" {
		t.Fatalf("expected role developer, got %q", claims.Role)
	}
}

func TestValidateTokenAcceptsAuthServiceTokens(t *testing.T) {
	jwtAuth := NewJWTAuth("local-secret", "auth-access-secret")

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":  "3f3e1d98-7736-4b6e-9ac3-c30ab4c5f622",
		"email":    "dev@example.com",
		"roles":    []string{"platform-admin", "developer"},
		"app_id":   "055b4c02-005e-4036-a4b3-7ab1eaccc840",
		"app_name": "kubeopera",
		"exp":      time.Now().Add(time.Hour).Unix(),
		"iat":      time.Now().Unix(),
		"nbf":      time.Now().Unix(),
	})

	signedToken, err := token.SignedString([]byte("auth-access-secret"))
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}

	claims, err := jwtAuth.ValidateToken(signedToken)
	if err != nil {
		t.Fatalf("ValidateToken() error = %v", err)
	}

	if claims.UserID != "3f3e1d98-7736-4b6e-9ac3-c30ab4c5f622" {
		t.Fatalf("expected auth-service user ID, got %q", claims.UserID)
	}
	if claims.Role != "platform-admin" {
		t.Fatalf("expected first role platform-admin, got %q", claims.Role)
	}
}
