package authmiddleware

// Canonical source, synced byte-for-byte like auth.go (see the note there
// and scripts/sync-shared-packages.sh). Services whose own middleware lives
// in a differently named package get a copy with only the package clause
// changed.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// JWKS holds auth-service's public signing keys, fetched from its
// /.well-known/jwks.json. Access tokens signed with auth-service's Ed25519
// key (alg EdDSA) verify against these; a service holding them can verify
// but never mint a token, unlike with the shared HS256 secret.
type JWKS struct {
	url    string
	client *http.Client
	// AllowHS256 keeps accepting tokens signed with the shared secret.
	// True until every token is EdDSA; AUTH_JWT_ALLOW_HS256=false turns it
	// off.
	AllowHS256 bool

	mu        sync.Mutex
	keys      map[string]ed25519.PublicKey
	fetchedAt time.Time
	triedAt   time.Time
}

const (
	jwksMaxAge     = time.Hour
	jwksRetryAfter = 30 * time.Second
)

// NewJWKS returns a key set read from url, or nil when url is empty
// (EdDSA tokens are then refused and only the shared secret works).
func NewJWKS(url string) *JWKS {
	url = strings.TrimSpace(url)
	if url == "" {
		return nil
	}
	return &JWKS{url: url, client: &http.Client{Timeout: 5 * time.Second}, AllowHS256: true}
}

// JWKSFromEnv reads AUTH_JWKS_URL (e.g. http://authapi/.well-known/jwks.json)
// and AUTH_JWT_ALLOW_HS256 (default true).
func JWKSFromEnv() *JWKS {
	k := NewJWKS(os.Getenv("AUTH_JWKS_URL"))
	if k != nil && strings.EqualFold(strings.TrimSpace(os.Getenv("AUTH_JWT_ALLOW_HS256")), "false") {
		k.AllowHS256 = false
	}
	return k
}

var (
	defaultJWKSOnce sync.Once
	defaultJWKS     *JWKS
)

// DefaultJWKS is JWKSFromEnv, read once on first use (after main has
// loaded any .env file).
func DefaultJWKS() *JWKS {
	defaultJWKSOnce.Do(func() { defaultJWKS = JWKSFromEnv() })
	return defaultJWKS
}

// candidateSecrets is the HS256 secrets to try a token with; with none
// configured it is a single nil, so an EdDSA token is still checked.
func candidateSecrets(secrets [][]byte) [][]byte {
	if len(secrets) == 0 {
		return [][]byte{nil}
	}
	return secrets
}

// Key returns the public key for kid, refetching the set when kid is
// unknown (at most every 30 s) or the set is over an hour old. A failed
// refetch keeps the keys already held.
func (k *JWKS) Key(kid string) (ed25519.PublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	pub, ok := k.keys[kid]
	if ok && now.Sub(k.fetchedAt) < jwksMaxAge {
		return pub, nil
	}
	if now.Sub(k.triedAt) >= jwksRetryAfter {
		k.triedAt = now
		if keys, err := k.fetch(); err == nil {
			k.keys, k.fetchedAt = keys, now
			pub, ok = keys[kid]
		}
	}
	if !ok {
		return nil, fmt.Errorf("unknown signing key %q", kid)
	}
	return pub, nil
}

func (k *JWKS) fetch() (map[string]ed25519.PublicKey, error) {
	resp, err := k.client.Get(k.url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks: status %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kty, Crv, X, Kid string
		} `json:"keys"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, err
	}
	keys := map[string]ed25519.PublicKey{}
	for _, key := range set.Keys {
		if key.Kty != "OKP" || key.Crv != "Ed25519" || key.Kid == "" {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(key.X)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			continue
		}
		keys[key.Kid] = ed25519.PublicKey(raw)
	}
	return keys, nil
}

// Keyfunc verifies an access token: EdDSA against jwks (by kid), HS256
// against secret while that is still allowed. Anything else is refused.
// Either argument may be nil.
func Keyfunc(secret []byte, jwks *JWKS) jwt.Keyfunc {
	return func(token *jwt.Token) (interface{}, error) {
		switch token.Method.(type) {
		case *jwt.SigningMethodEd25519:
			if jwks == nil {
				return nil, fmt.Errorf("EdDSA tokens need AUTH_JWKS_URL")
			}
			kid, _ := token.Header["kid"].(string)
			return jwks.Key(kid)
		case *jwt.SigningMethodHMAC:
			if len(secret) == 0 || (jwks != nil && !jwks.AllowHS256) {
				return nil, fmt.Errorf("HS256 tokens are not accepted")
			}
			return secret, nil
		default:
			return nil, fmt.Errorf("unexpected signing method %v", token.Header["alg"])
		}
	}
}
