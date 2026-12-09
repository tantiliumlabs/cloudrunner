// Package telemetrykey issues, lists, revokes and checks tenant telemetry
// ingest keys.
package telemetrykey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	domain "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// ErrInvalidName is returned for an empty or over-long key name.
var ErrInvalidName = errors.New("name is required (at most 100 characters)")

// MaxKeysPerTenant bounds how many active keys one tenant can hold.
const MaxKeysPerTenant = 20

// ErrTooManyKeys is returned when the tenant already holds MaxKeysPerTenant keys.
var ErrTooManyKeys = errors.New("this tenant already has the maximum number of ingest keys; revoke one first")

type Service struct {
	repo ports.TelemetryKeyRepository
	now  func() time.Time
}

func NewService(repo ports.TelemetryKeyRepository) *Service {
	return &Service{repo: repo, now: time.Now}
}

// Hash is how keys are stored and looked up.
func Hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Create issues a new key for tenantID. The plaintext is returned once and
// never stored.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, name string, createdBy *uuid.UUID) (string, *domain.Key, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", nil, ErrInvalidName
	}
	existing, err := s.repo.ListByTenant(ctx, tenantID)
	if err != nil {
		return "", nil, err
	}
	if len(existing) >= MaxKeysPerTenant {
		return "", nil, ErrTooManyKeys
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	plaintext := domain.KeyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	key := &domain.Key{
		TenantID:  tenantID,
		Name:      name,
		Prefix:    plaintext[:len(domain.KeyPrefix)+6],
		KeyHash:   Hash(plaintext),
		Signals:   []string{domain.SignalTraces},
		CreatedBy: createdBy,
	}
	if err := s.repo.Create(ctx, key); err != nil {
		return "", nil, err
	}
	return plaintext, key, nil
}

func (s *Service) List(ctx context.Context, tenantID uuid.UUID) ([]*domain.Key, error) {
	return s.repo.ListByTenant(ctx, tenantID)
}

func (s *Service) Revoke(ctx context.Context, tenantID, id uuid.UUID) error {
	return s.repo.Revoke(ctx, tenantID, id)
}

// Introspect returns the active key for plaintext, or
// ports.ErrTelemetryKeyNotFound. It records use at most once a minute, since
// callers check a key on every batch they send.
func (s *Service) Introspect(ctx context.Context, plaintext string) (*domain.Key, error) {
	if !strings.HasPrefix(plaintext, domain.KeyPrefix) {
		return nil, ports.ErrTelemetryKeyNotFound
	}
	key, err := s.repo.GetActiveByHash(ctx, Hash(plaintext))
	if err != nil {
		return nil, err
	}
	now := s.now()
	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) > time.Minute {
		_ = s.repo.TouchLastUsed(ctx, key.ID, now)
	}
	return key, nil
}
