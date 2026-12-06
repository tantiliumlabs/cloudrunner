package sealedsecrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// hybridDecrypt is the controller's side (sealed-secrets pkg/crypto
// HybridDecrypt), written out independently so the test checks the wire
// format, not just that the code agrees with itself. The format was also
// checked once against the dev cluster's controller.
func hybridDecrypt(t *testing.T, key *rsa.PrivateKey, ciphertext, label []byte) ([]byte, error) {
	t.Helper()
	n := int(binary.BigEndian.Uint16(ciphertext))
	sessionKey, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, key, ciphertext[2:2+n], label)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(sessionKey)
	aead, _ := cipher.NewGCM(block)
	return aead.Open(nil, make([]byte, aead.NonceSize()), ciphertext[2+n:], nil)
}

func testCert(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sealed-secret"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestSealOnlyOpensForTheSameSecret(t *testing.T) {
	key, certPEM := testCert(t)
	pub, err := ParseCert(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	out, err := NewWithKey(pub).Seal(context.Background(), "web", "web-env", []byte("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := base64.StdEncoding.DecodeString(out)
	if err != nil {
		t.Fatal(err)
	}
	got, err := hybridDecrypt(t, key, ct, []byte("web/web-env"))
	if err != nil || string(got) != "s3cret" {
		t.Fatalf("decrypt: %q %v", got, err)
	}
	// Strict scope: copying the value into another namespace or Secret
	// doesn't decrypt.
	if _, err := hybridDecrypt(t, key, ct, []byte("other/web-env")); err == nil {
		t.Fatal("decrypted under another namespace")
	}

	again, _ := NewWithKey(pub).Seal(context.Background(), "web", "web-env", []byte("s3cret"))
	if again == out {
		t.Fatal("sealing the same value twice gave the same ciphertext")
	}
	if _, err := NewWithKey(pub).Seal(context.Background(), "", "web-env", []byte("x")); err == nil {
		t.Fatal("sealed without a namespace")
	}
}

func TestCertificateIsFetchedOnceAndKeptWhenTheControllerIsDown(t *testing.T) {
	_, certPEM := testCert(t)
	var calls int32
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(certPEM)
	}))
	defer srv.Close()

	s := New(srv.URL)
	now := time.Now()
	s.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if _, err := s.Seal(context.Background(), "ns", "n", []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("fetched the certificate %d times, want 1", calls)
	}

	// Past the cache, with the controller down: keep the last certificate.
	down.Store(true)
	now = now.Add(2 * certTTL)
	if _, err := s.Seal(context.Background(), "ns", "n", []byte("v")); err != nil {
		t.Fatalf("stale certificate not used: %v", err)
	}

	// Never fetched: fail rather than store anything unsealed.
	if _, err := New(srv.URL).Seal(context.Background(), "ns", "n", []byte("v")); err == nil {
		t.Fatal("sealed without any certificate")
	}
}
