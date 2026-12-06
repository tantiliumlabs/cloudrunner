package jwt

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base32"
	"fmt"
	"strings"
	"time"

	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// registryTokenTTL is deliberately short -- these tokens only ever need to
// live long enough for one docker/containerd pull-or-push round trip, not
// a whole session.
const registryTokenTTL = 5 * time.Minute

type RegistryTokenService struct {
	privateKey *rsa.PrivateKey
	kid        string
	issuer     string
}

// NewRegistryTokenService parses privateKeyPEM (PKCS1 or PKCS8 RSA private
// key) and derives the JWT `kid` header distribution/distribution expects
// when verifying against a rootcertbundle: sha256 of the DER-encoded
// SubjectPublicKeyInfo, truncated to 30 bytes, base32-encoded, grouped in
// 4s with colons. Without an exactly-matching kid the registry rejects
// with "unable to get token signing key" even though the signature itself
// would otherwise verify fine -- confirmed empirically during this
// feature's Stage 0 prototype (see the platform plan doc), not guessed.
// This is libtrust's key-ID scheme, which distribution/distribution still
// uses for rootcertbundle-based token-auth verification.
func NewRegistryTokenService(privateKeyPEM []byte, issuer string) (ports.RegistryTokenService, error) {
	key, err := jwtlib.ParseRSAPrivateKeyFromPEM(privateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse registry token signing key: %w", err)
	}

	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal registry token public key: %w", err)
	}
	sum := sha256.Sum256(der)
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:30])

	var groups []string
	for i := 0; i < len(b32); i += 4 {
		groups = append(groups, b32[i:i+4])
	}

	return &RegistryTokenService{
		privateKey: key,
		kid:        strings.Join(groups, ":"),
		issuer:     issuer,
	}, nil
}

func (s *RegistryTokenService) IssueToken(subject, service string, access []ports.RegistryAccessEntry) (string, time.Time, error) {
	now := time.Now()
	expiresAt := now.Add(registryTokenTTL)

	claims := jwtlib.MapClaims{
		"iss":    s.issuer,
		"sub":    subject,
		"aud":    service,
		"exp":    expiresAt.Unix(),
		"nbf":    now.Add(-10 * time.Second).Unix(),
		"iat":    now.Unix(),
		"jti":    uuid.NewString(),
		"access": access,
	}

	token := jwtlib.NewWithClaims(jwtlib.SigningMethodRS256, claims)
	token.Header["kid"] = s.kid

	signed, err := token.SignedString(s.privateKey)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign registry token: %w", err)
	}
	return signed, expiresAt, nil
}
