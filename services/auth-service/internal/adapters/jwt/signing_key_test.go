package jwt

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func newKeyPEM(t *testing.T) (privPEM, pubPEM []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	pubDER, _ := x509.MarshalPKIXPublicKey(pub)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
}

func issue(t *testing.T, svc interface {
	GenerateAccessToken(context.Context, uuid.UUID, string, uuid.UUID, string, []string, []string, string, string) (string, error)
}) string {
	t.Helper()
	tok, err := svc.GenerateAccessToken(context.Background(), uuid.New(), "a@b.c", uuid.New(), "app", []string{"r"}, nil, "t1", "customer")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestEdDSAIssuedTokensCarryKidAndIssuerAndVerify(t *testing.T) {
	privPEM, _ := newKeyPEM(t)
	keys, err := ParseSigningKeys(privPEM, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewTokenService("shared", "refresh", time.Minute, time.Hour, WithSigningKeys(keys, true, "tantilium-auth"))
	tok := issue(t, svc)

	parsed, _, err := jwtlib.NewParser().ParseUnverified(tok, jwtlib.MapClaims{})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Method.Alg() != "EdDSA" || parsed.Header["kid"] != keys.KeyID() {
		t.Fatalf("header %v", parsed.Header)
	}
	if iss, _ := parsed.Claims.GetIssuer(); iss != "tantilium-auth" {
		t.Fatalf("iss %q", iss)
	}
	claims, err := svc.ValidateToken(context.Background(), tok)
	if err != nil || claims.UserType != "customer" || claims.TenantID != "t1" {
		t.Fatalf("validate: %+v %v", claims, err)
	}
	// The shared secret cannot verify it, so a service holding only the
	// secret could not have minted it either.
	if _, err := jwtlib.Parse(tok, func(*jwtlib.Token) (interface{}, error) { return []byte("shared"), nil }); err == nil {
		t.Fatal("an EdDSA token must not verify with the shared secret")
	}
}

func TestHS256StillAcceptedDuringSwitch(t *testing.T) {
	privPEM, _ := newKeyPEM(t)
	keys, _ := ParseSigningKeys(privPEM, nil)
	old := NewTokenService("shared", "refresh", time.Minute, time.Hour)
	tok := issue(t, old)

	switched := NewTokenService("shared", "refresh", time.Minute, time.Hour, WithSigningKeys(keys, true, "tantilium-auth"))
	if _, err := switched.ValidateToken(context.Background(), tok); err != nil {
		t.Fatalf("an HS256 token issued before the switch must still verify: %v", err)
	}
}

func TestPublishOnlyKeepsIssuingHS256(t *testing.T) {
	privPEM, _ := newKeyPEM(t)
	keys, _ := ParseSigningKeys(privPEM, nil)
	svc := NewTokenService("shared", "refresh", time.Minute, time.Hour, WithSigningKeys(keys, false, "tantilium-auth"))
	parsed, _, _ := jwtlib.NewParser().ParseUnverified(issue(t, svc), jwtlib.MapClaims{})
	if parsed.Method.Alg() != "HS256" {
		t.Fatalf("expected HS256 until EdDSA is switched on, got %s", parsed.Method.Alg())
	}
}

func TestUnknownKidAndForeignKeyRejected(t *testing.T) {
	privA, _ := newKeyPEM(t)
	privB, _ := newKeyPEM(t)
	a, _ := ParseSigningKeys(privA, nil)
	b, _ := ParseSigningKeys(privB, nil)
	tokB := issue(t, NewTokenService("s", "r", time.Minute, time.Hour, WithSigningKeys(b, true, "x")))
	if _, err := NewTokenService("s", "r", time.Minute, time.Hour, WithSigningKeys(a, true, "x")).ValidateToken(context.Background(), tokB); err == nil {
		t.Fatal("a token signed with another key must be rejected")
	}
}

func TestRotationKeepsOldKeyPublishedAndValid(t *testing.T) {
	oldPriv, oldPub := newKeyPEM(t)
	newPriv, _ := newKeyPEM(t)
	oldKeys, _ := ParseSigningKeys(oldPriv, nil)
	tok := issue(t, NewTokenService("s", "r", time.Minute, time.Hour, WithSigningKeys(oldKeys, true, "x")))

	rotated, err := ParseSigningKeys(newPriv, oldPub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewTokenService("s", "r", time.Minute, time.Hour, WithSigningKeys(rotated, true, "x")).ValidateToken(context.Background(), tok); err != nil {
		t.Fatalf("token signed with the previous key must verify after rotation: %v", err)
	}

	rec := httptest.NewRecorder()
	JWKSHandler(rotated).ServeHTTP(rec, httptest.NewRequest("GET", "/.well-known/jwks.json", nil))
	var set struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Keys) != 2 || set.Keys[0]["kid"] != rotated.KeyID() || set.Keys[1]["kid"] != oldKeys.KeyID() {
		t.Fatalf("jwks %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"d"`) {
		t.Fatal("JWKS must never contain private key material")
	}
}

func TestJWKSEmptyWithoutKey(t *testing.T) {
	rec := httptest.NewRecorder()
	JWKSHandler(nil).ServeHTTP(rec, httptest.NewRequest("GET", "/.well-known/jwks.json", nil))
	if rec.Body.String() != `{"keys":[]}` {
		t.Fatalf("got %s", rec.Body)
	}
}

func TestRejectsNonEd25519Key(t *testing.T) {
	if _, err := ParseSigningKeys([]byte("not pem"), nil); err == nil {
		t.Fatal("expected an error")
	}
}
