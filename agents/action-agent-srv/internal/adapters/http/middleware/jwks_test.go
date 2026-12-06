package middleware

// Tests the canonical pkg/authmiddleware/jwks.go through this synced copy.

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func jwksServer(t *testing.T, kid string, pub ed25519.PublicKey) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprintf(w, `{"keys":[{"kty":"OKP","crv":"Ed25519","alg":"EdDSA","use":"sig","kid":%q,"x":%q}]}`,
			kid, base64.RawURLEncoding.EncodeToString(pub))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func signEdDSA(t *testing.T, kid string, priv ed25519.PrivateKey) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"user_id": "u1", "email": "a@b.c", "user_type": "customer", "tenant_id": "t1",
		"exp": time.Now().Add(time.Minute).Unix(),
	})
	tok.Header["kid"] = kid
	s, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func signHS(t *testing.T, secret string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "email": "a@b.c", "exp": time.Now().Add(time.Minute).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newAuth(secret string, jwks *JWKS) *JWTAuth {
	j := NewJWTAuth(secret)
	j.jwks = jwks
	return j
}

func TestEdDSATokenVerifiesAgainstJWKS(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, hits := jwksServer(t, "k1", pub)
	j := newAuth("shared", NewJWKS(srv.URL))

	claims, err := j.ValidateToken(signEdDSA(t, "k1", priv))
	if err != nil || claims.TenantID != "t1" || claims.UserType != "customer" {
		t.Fatalf("got %+v, %v", claims, err)
	}
	if _, err := j.ValidateToken(signEdDSA(t, "k1", priv)); err != nil || atomic.LoadInt32(hits) != 1 {
		t.Fatalf("expected the key set to be cached, fetches=%d err=%v", *hits, err)
	}
}

func TestEdDSAWithOtherKeyOrUnknownKidRejected(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	srv, _ := jwksServer(t, "k1", pub)
	j := newAuth("shared", NewJWKS(srv.URL))

	if _, err := j.ValidateToken(signEdDSA(t, "k1", otherPriv)); err == nil {
		t.Fatal("a token signed with a key not in the set must be rejected")
	}
	if _, err := j.ValidateToken(signEdDSA(t, "nope", otherPriv)); err == nil {
		t.Fatal("an unknown kid must be rejected")
	}
}

func TestEdDSARefusedWithoutJWKS(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := newAuth("shared", nil).ValidateToken(signEdDSA(t, "k1", priv)); err == nil {
		t.Fatal("EdDSA must be refused when AUTH_JWKS_URL is unset")
	}
}

func TestHS256AcceptedUntilTurnedOff(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	srv, _ := jwksServer(t, "k1", pub)
	jwks := NewJWKS(srv.URL)
	j := newAuth("shared", jwks)
	tok := signHS(t, "shared")

	if _, err := j.ValidateToken(tok); err != nil {
		t.Fatalf("HS256 must still verify during the switch: %v", err)
	}
	jwks.AllowHS256 = false
	if _, err := j.ValidateToken(tok); err == nil {
		t.Fatal("HS256 must be refused once AUTH_JWT_ALLOW_HS256=false")
	}
}

func TestEdDSAOnlyWithNoSecret(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, _ := jwksServer(t, "k1", pub)
	j := newAuth("", NewJWKS(srv.URL))
	if _, err := j.ValidateToken(signEdDSA(t, "k1", priv)); err != nil {
		t.Fatalf("a service with no shared secret must still verify EdDSA: %v", err)
	}
}

func TestNoneAlgRejected(t *testing.T) {
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"user_id": "u", "email": "e"}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := newAuth("shared", nil).ValidateToken(tok); err == nil {
		t.Fatal("alg none must be rejected")
	}
}
