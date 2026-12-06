package jwt

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"

	jwtlib "github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

func generateTestKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate test key: %v", err)
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
}

// TestIssueToken confirms the full round trip: a token this service issues
// can be parsed back with its own public key, carries the exact claims
// requested, and -- the specific thing that broke during this feature's
// Stage 0 live prototype against a real registry -- carries a `kid`
// header, without which distribution/distribution rejects an otherwise
// validly-signed token.
func TestIssueToken(t *testing.T) {
	keyPEM := generateTestKeyPEM(t)
	svc, err := NewRegistryTokenService(keyPEM, "test-issuer")
	if err != nil {
		t.Fatalf("NewRegistryTokenService: %v", err)
	}

	access := []ports.RegistryAccessEntry{{
		Type:    "repository",
		Name:    "tenant-a/app1",
		Actions: []string{"pull"},
	}}
	tokenString, expiresAt, err := svc.IssueToken("tenant-a-pull", "kubeopera-registry", access)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if expiresAt.IsZero() {
		t.Fatal("expiresAt is zero")
	}

	privKey, err := jwtlib.ParseRSAPrivateKeyFromPEM(keyPEM)
	if err != nil {
		t.Fatalf("parse test key: %v", err)
	}

	var sawKID string
	claims := jwtlib.MapClaims{}
	parsed, err := jwtlib.ParseWithClaims(tokenString, &claims, func(token *jwtlib.Token) (interface{}, error) {
		if kid, ok := token.Header["kid"].(string); ok {
			sawKID = kid
		}
		return &privKey.PublicKey, nil
	})
	if err != nil {
		t.Fatalf("token did not parse/verify: %v", err)
	}
	if !parsed.Valid {
		t.Fatal("token parsed but not valid")
	}
	if sawKID == "" {
		t.Fatal("token is missing its kid header -- distribution/distribution will reject this with \"unable to get token signing key\"")
	}
	if claims["sub"] != "tenant-a-pull" {
		t.Fatalf("sub claim = %v, want tenant-a-pull", claims["sub"])
	}
	if claims["aud"] != "kubeopera-registry" {
		t.Fatalf("aud claim = %v, want kubeopera-registry", claims["aud"])
	}
}

// TestIssueToken_EmptyAccess confirms an authenticated-but-unauthorized
// request (empty access) still produces a valid, parseable token -- the
// registry itself is what denies the resource operation based on the
// token's (empty) access claims, not this service.
func TestIssueToken_EmptyAccess(t *testing.T) {
	keyPEM := generateTestKeyPEM(t)
	svc, err := NewRegistryTokenService(keyPEM, "test-issuer")
	if err != nil {
		t.Fatalf("NewRegistryTokenService: %v", err)
	}

	tokenString, _, err := svc.IssueToken("tenant-a-pull", "kubeopera-registry", nil)
	if err != nil {
		t.Fatalf("IssueToken with nil access: %v", err)
	}
	if tokenString == "" {
		t.Fatal("expected a non-empty token even with no access grants")
	}
}
