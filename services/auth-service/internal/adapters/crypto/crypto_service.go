package crypto

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type CryptoService struct {
	masterKey []byte
}

func NewCryptoService(masterKey string) ports.CryptoService {
	return &CryptoService{
		masterKey: []byte(masterKey),
	}
}

func (cryptoService *CryptoService) Encrypt(ctx context.Context, plaintext []byte, keyID uuid.UUID) ([]byte, error) {
	block, err := aes.NewCipher(cryptoService.masterKey)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}

	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)
	return ciphertext, nil
}

func (cryptoService *CryptoService) Decrypt(ctx context.Context, ciphertext []byte, keyID uuid.UUID) ([]byte, error) {
	block, err := aes.NewCipher(cryptoService.masterKey)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertext := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}

	return plaintext, nil
}

func (cryptoService *CryptoService) Hash(ctx context.Context, data string) (string, error) {
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:]), nil
}

func (cryptoService *CryptoService) GenerateAPIKey(ctx context.Context) (key, hash string, err error) {
	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", "", err
	}

	key = base64.URLEncoding.EncodeToString(randomBytes)
	hashBytes := sha256.Sum256([]byte(key))
	hash = hex.EncodeToString(hashBytes[:])

	return key, hash, nil
}

func (cryptoService *CryptoService) VerifyCertificate(ctx context.Context, certPEM []byte) (bool, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return false, fmt.Errorf("failed to parse certificate PEM")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, err
	}

	// Basic validation
	now := context.Background()
	if now != nil && cert.NotAfter.Before(cert.NotBefore) {
		return false, fmt.Errorf("certificate has expired")
	}

	return true, nil
}
