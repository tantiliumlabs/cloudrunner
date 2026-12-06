package jwt

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
)

// Access tokens can be signed with an Ed25519 key instead of the shared
// HS256 secret. With the shared secret, every service that verifies tokens
// can also mint them, so one leaked copy lets anyone impersonate any user.
// With a private key held only by auth-service, services verify with the
// public key from /.well-known/jwks.json and cannot mint.

// SigningKeys is auth-service's Ed25519 private key plus any older public
// keys still published for verification while tokens signed with them
// expire (key rotation).
type SigningKeys struct {
	private ed25519.PrivateKey
	kid     string
	// verify maps kid to every public key tokens may be verified with,
	// including the current one.
	verify map[string]ed25519.PublicKey
	// order lists verify's kids, current first, for a stable JWKS.
	order []string
}

// ParseSigningKeys reads a PKCS#8 PEM Ed25519 private key and, optionally,
// a PEM bundle of older PKIX Ed25519 public keys to keep publishing.
func ParseSigningKeys(privatePEM, previousPublicPEM []byte) (*SigningKeys, error) {
	block, _ := pem.Decode(privatePEM)
	if block == nil {
		return nil, errors.New("signing key: no PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("signing key: want Ed25519, got %T", parsed)
	}
	pub := priv.Public().(ed25519.PublicKey)
	k := &SigningKeys{private: priv, kid: keyID(pub), verify: map[string]ed25519.PublicKey{}}
	k.add(pub)

	rest := previousPublicPEM
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		p, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("previous public key: %w", err)
		}
		ep, ok := p.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("previous public key: want Ed25519, got %T", p)
		}
		k.add(ep)
	}
	return k, nil
}

func (k *SigningKeys) add(pub ed25519.PublicKey) {
	id := keyID(pub)
	if _, ok := k.verify[id]; ok {
		return
	}
	k.verify[id] = pub
	k.order = append(k.order, id)
}

// KeyID is the current key's kid.
func (k *SigningKeys) KeyID() string { return k.kid }

// PublicKey returns the verification key for kid.
func (k *SigningKeys) PublicKey(kid string) (ed25519.PublicKey, bool) {
	p, ok := k.verify[kid]
	return p, ok
}

// keyID is the RFC 7638 JWK thumbprint of an Ed25519 public key, so the
// same key always gets the same kid.
func keyID(pub ed25519.PublicKey) string {
	x := base64.RawURLEncoding.EncodeToString(pub)
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type jwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
}

// JWKS is the public key set, in RFC 7517 form.
func (k *SigningKeys) JWKS() map[string][]jwk {
	keys := make([]jwk, 0, len(k.order))
	for _, id := range k.order {
		keys = append(keys, jwk{
			Kty: "OKP", Crv: "Ed25519", Alg: "EdDSA", Use: "sig", Kid: id,
			X: base64.RawURLEncoding.EncodeToString(k.verify[id]),
		})
	}
	return map[string][]jwk{"keys": keys}
}

// JWKSHandler serves the public key set at /.well-known/jwks.json. With no
// signing key configured it serves an empty set, so verifiers can be
// pointed at it before the key exists.
func JWKSHandler(k *SigningKeys) http.Handler {
	var body []byte
	if k == nil {
		body = []byte(`{"keys":[]}`)
	} else {
		body, _ = json.Marshal(k.JWKS())
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/jwk-set+json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(body)
	})
}
