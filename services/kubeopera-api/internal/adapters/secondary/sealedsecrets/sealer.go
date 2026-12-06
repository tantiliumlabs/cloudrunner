// Package sealedsecrets encrypts values for the cluster's Sealed Secrets
// controller, the same way kubeseal does, so kubeopera-api never has to
// store a secret it was given.
package sealedsecrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// certTTL is how long a fetched certificate is used before fetching it
// again. The controller renews its key every 30 days and keeps the old
// ones, so a value sealed with a slightly old certificate still unseals.
const certTTL = time.Hour

const sessionKeyBytes = 32

// Sealer fetches the controller's public certificate from certURL (its
// /v1/cert.pem endpoint) and seals values with it.
type Sealer struct {
	certURL string
	http    *http.Client
	now     func() time.Time
	rand    io.Reader

	mu      sync.Mutex
	key     *rsa.PublicKey
	fetched time.Time
}

var _ ports.SecretSealer = (*Sealer)(nil)

func New(certURL string) *Sealer {
	return &Sealer{certURL: certURL, http: &http.Client{Timeout: 10 * time.Second}, now: time.Now, rand: rand.Reader}
}

// NewWithKey seals with a fixed public key (tests, or a certificate given
// in configuration).
func NewWithKey(key *rsa.PublicKey) *Sealer {
	return &Sealer{key: key, fetched: time.Unix(1<<62, 0), now: time.Now, rand: rand.Reader}
}

// ParseCert reads the controller's certificate (PEM).
func ParseCert(pemBytes []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate found")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("sealed secrets certificate does not hold an RSA key")
	}
	return key, nil
}

func (s *Sealer) publicKey(ctx context.Context) (*rsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key != nil && s.now().Sub(s.fetched) < certTTL {
		return s.key, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.certURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return s.staleOr(fmt.Errorf("fetch sealed secrets certificate: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s.staleOr(fmt.Errorf("fetch sealed secrets certificate: HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return s.staleOr(err)
	}
	key, err := ParseCert(body)
	if err != nil {
		return nil, err
	}
	s.key, s.fetched = key, s.now()
	return key, nil
}

// staleOr keeps sealing with the last certificate while the controller is
// briefly unreachable; with none fetched yet it returns err.
func (s *Sealer) staleOr(err error) (*rsa.PublicKey, error) {
	if s.key != nil {
		return s.key, nil
	}
	return nil, err
}

// Seal encrypts value for the Secret name in namespace and returns it
// base64-encoded, as a SealedSecret's encryptedData expects.
func (s *Sealer) Seal(ctx context.Context, namespace, name string, value []byte) (string, error) {
	if namespace == "" || name == "" {
		return "", errors.New("sealing needs the Secret's namespace and name")
	}
	key, err := s.publicKey(ctx)
	if err != nil {
		return "", err
	}
	ct, err := hybridEncrypt(s.rand, key, value, []byte(namespace+"/"+name))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

// hybridEncrypt matches sealed-secrets' pkg/crypto HybridEncrypt: a fresh
// AES-256-GCM key encrypts the value, and RSA-OAEP (SHA-256, with the
// scope as label) encrypts that key. Output: 2-byte big-endian length of
// the RSA part, the RSA part, then the GCM ciphertext. The session key is
// used once, so a zero nonce is safe.
func hybridEncrypt(rnd io.Reader, pub *rsa.PublicKey, plaintext, label []byte) ([]byte, error) {
	sessionKey := make([]byte, sessionKeyBytes)
	if _, err := io.ReadFull(rnd, sessionKey); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(sessionKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	rsaCiphertext, err := rsa.EncryptOAEP(sha256.New(), rnd, pub, sessionKey, label)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 2, 2+len(rsaCiphertext)+len(plaintext)+aead.Overhead())
	binary.BigEndian.PutUint16(out, uint16(len(rsaCiphertext)))
	out = append(out, rsaCiphertext...)
	return aead.Seal(out, make([]byte, aead.NonceSize()), plaintext, nil), nil
}
