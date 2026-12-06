package services

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
)

// ErrSecretsUnavailable means no WEBHOOK_SECRET_KEY is configured, so
// engine=argo pipelines (which each need their own webhook secret) can't
// be created or matched.
var ErrSecretsUnavailable = errors.New("webhook secret encryption key not configured")

// SecretBox encrypts per-pipeline webhook secrets at rest (AES-256-GCM).
// They're encrypted rather than hashed because checking a GitHub HMAC
// signature needs the plaintext secret.
type SecretBox struct {
	aead cipher.AEAD
}

// NewSecretBox takes a base64-encoded 32-byte key. An empty key returns
// (nil, nil): the feature is simply off.
func NewSecretBox(keyB64 string) (*SecretBox, error) {
	if keyB64 == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		return nil, fmt.Errorf("decode key: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SecretBox{aead: aead}, nil
}

// Seal returns nonce||ciphertext.
func (b *SecretBox) Seal(plaintext string) ([]byte, error) {
	if b == nil {
		return nil, ErrSecretsUnavailable
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

// Open reverses Seal.
func (b *SecretBox) Open(sealed []byte) (string, error) {
	if b == nil {
		return "", ErrSecretsUnavailable
	}
	n := b.aead.NonceSize()
	if len(sealed) < n {
		return "", errors.New("sealed secret too short")
	}
	plain, err := b.aead.Open(nil, sealed[:n], sealed[n:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
