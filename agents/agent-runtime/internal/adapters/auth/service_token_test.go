package auth

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestServiceTokenIssuer_Mint_NoSecret_ReturnsError(t *testing.T) {
	issuer := NewServiceTokenIssuer("")
	if _, err := issuer.Mint(); err != ErrNoServiceSecret {
		t.Fatalf("expected ErrNoServiceSecret, got %v", err)
	}
}

func TestServiceTokenIssuer_Mint_ProducesValidSignedToken(t *testing.T) {
	issuer := NewServiceTokenIssuer("test-secret")
	tokenString, err := issuer.Mint()
	if err != nil {
		t.Fatalf("Mint returned error: %v", err)
	}

	token, err := jwt.ParseWithClaims(tokenString, &serviceClaims{}, func(t *jwt.Token) (interface{}, error) {
		return []byte("test-secret"), nil
	})
	if err != nil {
		t.Fatalf("failed to parse minted token: %v", err)
	}
	if !token.Valid {
		t.Fatal("expected minted token to be valid")
	}

	claims, ok := token.Claims.(*serviceClaims)
	if !ok {
		t.Fatal("expected serviceClaims")
	}
	if claims.UserID == "" || claims.Email == "" {
		t.Fatalf("expected non-empty user_id and email, got %+v", claims)
	}
	if claims.TenantID != "" {
		t.Fatalf("expected empty tenant_id (platform-wide identity), got %q", claims.TenantID)
	}
}

func TestServiceTokenIssuer_Mint_RejectsWrongSecret(t *testing.T) {
	issuer := NewServiceTokenIssuer("test-secret")
	tokenString, err := issuer.Mint()
	if err != nil {
		t.Fatalf("Mint returned error: %v", err)
	}

	_, err = jwt.ParseWithClaims(tokenString, &serviceClaims{}, func(t *jwt.Token) (interface{}, error) {
		return []byte("wrong-secret"), nil
	})
	if err == nil {
		t.Fatal("expected parsing to fail with the wrong secret")
	}
}
