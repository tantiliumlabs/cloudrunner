// Package aicredential implements the AI-provider key resolution policy:
// a tenant's own configured key always wins; otherwise the platform's
// shared (host) key is used, if an admin has enabled sharing, metered
// against that tenant's quota; otherwise AI features are unavailable
// until a key is configured. See migrations/026_create_ai_credentials.sql
// for the schema-level rationale and the two deployment models this one
// policy covers without a hardcoded mode flag.
package aicredential

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	domainai "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type Service struct {
	repo   ports.AICredentialRepository
	crypto ports.CryptoService
}

func NewService(repo ports.AICredentialRepository, crypto ports.CryptoService) *Service {
	return &Service{repo: repo, crypto: crypto}
}

// ResolveResult is what a caller (app-advisor-srv, agent-runtime,
// recommendation-agent-srv, kubeopera-ai, the frontend AI chat route)
// actually needs to make one AI call: either a real APIKey plus which
// scope it came from (Source, used to decide whether to report usage
// back via RecordUsage), or a reason no call can be made.
type ResolveResult struct {
	APIKey        string
	Source        string // "tenant" | "host"
	NotConfigured bool
	QuotaExceeded bool
}

// Status is the self-service view returned to a tenant or platform admin
// -- deliberately never carries the plaintext key, only enough to render
// a settings UI (matches this codebase's established "shown once, never
// re-returned" convention for secrets, e.g. Phase 6's reporting tokens).
type Status struct {
	Configured          bool
	KeyLast4            string
	SharingEnabled      bool
	QuotaRequestsPerDay *int
	QuotaTokensPerMonth *int64
}

const (
	quotaRequestWindow = 24 * time.Hour
	quotaTokenWindow   = 30 * 24 * time.Hour
)

// Resolve implements the policy described in the package doc comment.
func (s *Service) Resolve(ctx context.Context, tenantID uuid.UUID, provider string) (*ResolveResult, error) {
	tenantCred, err := s.repo.GetByTenantID(ctx, tenantID, provider)
	if err != nil && !errors.Is(err, ports.ErrAICredentialNotFound) {
		return nil, fmt.Errorf("look up tenant ai credential: %w", err)
	}
	if tenantCred != nil {
		plaintext, decErr := s.decrypt(ctx, tenantCred.EncryptedKey)
		if decErr != nil {
			return nil, fmt.Errorf("decrypt tenant ai credential: %w", decErr)
		}
		return &ResolveResult{APIKey: plaintext, Source: domainai.ScopeTenant}, nil
	}

	platformCred, err := s.repo.GetPlatform(ctx, provider)
	if err != nil {
		if errors.Is(err, ports.ErrAICredentialNotFound) {
			return &ResolveResult{NotConfigured: true}, nil
		}
		return nil, fmt.Errorf("look up platform ai credential: %w", err)
	}
	if !platformCred.SharingEnabled {
		return &ResolveResult{NotConfigured: true}, nil
	}

	if exceeded, err := s.quotaExceeded(ctx, tenantID, provider, platformCred); err != nil {
		return nil, err
	} else if exceeded {
		return &ResolveResult{QuotaExceeded: true}, nil
	}

	plaintext, err := s.decrypt(ctx, platformCred.EncryptedKey)
	if err != nil {
		return nil, fmt.Errorf("decrypt platform ai credential: %w", err)
	}
	return &ResolveResult{APIKey: plaintext, Source: "host"}, nil
}

func (s *Service) quotaExceeded(ctx context.Context, tenantID uuid.UUID, provider string, platformCred *domainai.Credential) (bool, error) {
	if platformCred.QuotaRequestsPerDay == nil && platformCred.QuotaTokensPerMonth == nil {
		return false, nil
	}
	now := time.Now().UTC()
	if platformCred.QuotaRequestsPerDay != nil {
		reqCount, _, err := s.repo.SumUsageSince(ctx, tenantID, provider, now.Add(-quotaRequestWindow))
		if err != nil {
			return false, fmt.Errorf("check request quota: %w", err)
		}
		if reqCount >= *platformCred.QuotaRequestsPerDay {
			return true, nil
		}
	}
	if platformCred.QuotaTokensPerMonth != nil {
		_, tokenCount, err := s.repo.SumUsageSince(ctx, tenantID, provider, now.Add(-quotaTokenWindow))
		if err != nil {
			return false, fmt.Errorf("check token quota: %w", err)
		}
		if tokenCount >= *platformCred.QuotaTokensPerMonth {
			return true, nil
		}
	}
	return false, nil
}

// RecordUsage is fire-and-forget from the caller's perspective -- only
// meaningful when the prior Resolve's Source was "host"; a tenant's own
// key usage is never recorded.
func (s *Service) RecordUsage(ctx context.Context, tenantID uuid.UUID, provider string, inputTokens, outputTokens int) error {
	return s.repo.RecordUsage(ctx, &domainai.UsageEvent{
		TenantID:     tenantID,
		Provider:     provider,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
	})
}

// ─── Tenant self-service ───────────────────────────────────────────────────

func (s *Service) GetTenantStatus(ctx context.Context, tenantID uuid.UUID, provider string) (*Status, error) {
	cred, err := s.repo.GetByTenantID(ctx, tenantID, provider)
	if err != nil {
		if errors.Is(err, ports.ErrAICredentialNotFound) {
			return &Status{Configured: false}, nil
		}
		return nil, fmt.Errorf("look up tenant ai credential: %w", err)
	}
	return &Status{Configured: true, KeyLast4: cred.KeyLast4}, nil
}

func (s *Service) SetTenantKey(ctx context.Context, tenantID uuid.UUID, provider, plaintextKey string) error {
	encrypted, err := s.encrypt(ctx, plaintextKey)
	if err != nil {
		return fmt.Errorf("encrypt tenant ai credential: %w", err)
	}
	return s.repo.Upsert(ctx, &domainai.Credential{
		Scope:        domainai.ScopeTenant,
		TenantID:     &tenantID,
		Provider:     provider,
		EncryptedKey: encrypted,
		KeyLast4:     domainai.KeyLast4(plaintextKey),
	})
}

func (s *Service) DeleteTenantKey(ctx context.Context, tenantID uuid.UUID, provider string) error {
	cred, err := s.repo.GetByTenantID(ctx, tenantID, provider)
	if err != nil {
		if errors.Is(err, ports.ErrAICredentialNotFound) {
			return nil // already gone -- idempotent delete
		}
		return fmt.Errorf("look up tenant ai credential: %w", err)
	}
	return s.repo.Delete(ctx, cred.ID)
}

// ─── Platform-admin (host key) ─────────────────────────────────────────────

func (s *Service) GetHostStatus(ctx context.Context, provider string) (*Status, error) {
	cred, err := s.repo.GetPlatform(ctx, provider)
	if err != nil {
		if errors.Is(err, ports.ErrAICredentialNotFound) {
			return &Status{Configured: false}, nil
		}
		return nil, fmt.Errorf("look up platform ai credential: %w", err)
	}
	return &Status{
		Configured:          true,
		KeyLast4:            cred.KeyLast4,
		SharingEnabled:      cred.SharingEnabled,
		QuotaRequestsPerDay: cred.QuotaRequestsPerDay,
		QuotaTokensPerMonth: cred.QuotaTokensPerMonth,
	}, nil
}

// SetHostKeyInput matches HostKeyOptions 1:1; kept as separate params on
// the constructor so callers can't accidentally leave a field zero-valued
// by forgetting to set it on a shared struct.
func (s *Service) SetHostKey(ctx context.Context, provider, plaintextKey string, sharingEnabled bool, quotaRequestsPerDay *int, quotaTokensPerMonth *int64) error {
	encrypted, err := s.encrypt(ctx, plaintextKey)
	if err != nil {
		return fmt.Errorf("encrypt platform ai credential: %w", err)
	}
	return s.repo.Upsert(ctx, &domainai.Credential{
		Scope:               domainai.ScopePlatform,
		Provider:            provider,
		EncryptedKey:        encrypted,
		KeyLast4:            domainai.KeyLast4(plaintextKey),
		SharingEnabled:      sharingEnabled,
		QuotaRequestsPerDay: quotaRequestsPerDay,
		QuotaTokensPerMonth: quotaTokensPerMonth,
	})
}

// ─── Encryption helpers ─────────────────────────────────────────────────────

// keyID is passed to CryptoService.Encrypt/Decrypt but ignored by its
// current single-master-key implementation (crypto.CryptoService) --
// uuid.Nil rather than inventing per-row key IDs the implementation
// doesn't consult; revisit if CryptoService ever gains real per-key
// rotation.
var cryptoKeyID uuid.UUID

func (s *Service) encrypt(ctx context.Context, plaintext string) ([]byte, error) {
	return s.crypto.Encrypt(ctx, []byte(plaintext), cryptoKeyID)
}

func (s *Service) decrypt(ctx context.Context, ciphertext []byte) (string, error) {
	plaintext, err := s.crypto.Decrypt(ctx, ciphertext, cryptoKeyID)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}
