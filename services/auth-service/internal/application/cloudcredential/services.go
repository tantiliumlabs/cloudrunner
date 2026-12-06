// Package cloudcredential implements platform-admin CRUD + resolution for
// cloud-provider credentials used by cluster-provisioner (Phase 15, Tier 2)
// to run Terraform against a real cloud account. Platform-scope only, no
// tenant dimension and no resolution policy to speak of (unlike
// application/aicredential) -- a caller always asks for one specific
// credential by ID. See migrations/027_create_cloud_credentials.sql for
// the schema rationale.
package cloudcredential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	domaincloud "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudcredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type Service struct {
	repo   ports.CloudCredentialRepository
	crypto ports.CryptoService
}

func NewService(repo ports.CloudCredentialRepository, crypto ports.CryptoService) *Service {
	return &Service{repo: repo, crypto: crypto}
}

// Payload is the plaintext shape encrypted into Credential.EncryptedPayload.
// Which fields are populated is driven by CredentialType: AccessKeyID +
// SecretAccessKey for "access_key"; RoleARN (+ optional ExternalID, +
// optional base AccessKeyID/SecretAccessKey to assume the role from) for
// "assume_role".
type Payload struct {
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	RoleARN         string `json:"role_arn,omitempty"`
	ExternalID      string `json:"external_id,omitempty"`
}

// lastFour fingerprints whichever field is the actual secret worth
// displaying a hint of -- SecretAccessKey when present (both credential
// types can carry a base access-key pair), else RoleARN as a fallback so a
// bare assume_role credential still shows something recognizable.
func (p Payload) lastFour() string {
	if p.SecretAccessKey != "" {
		return domaincloud.KeyLast4(p.SecretAccessKey)
	}
	return domaincloud.KeyLast4(p.RoleARN)
}

// Status is the self-service/admin display view -- deliberately never
// carries the plaintext payload, matching this codebase's established
// "shown once at creation, never re-returned" convention for secrets.
type Status struct {
	ID             uuid.UUID
	Provider       string
	CredentialType string
	Label          string
	KeyLast4       string
}

func (s *Service) List(ctx context.Context, provider string) ([]*Status, error) {
	creds, err := s.repo.List(ctx, provider)
	if err != nil {
		return nil, fmt.Errorf("list cloud credentials: %w", err)
	}
	statuses := make([]*Status, 0, len(creds))
	for _, cred := range creds {
		statuses = append(statuses, toStatus(cred))
	}
	return statuses, nil
}

func (s *Service) Create(ctx context.Context, provider, credentialType, label string, payload Payload) (*Status, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal cloud credential payload: %w", err)
	}
	encrypted, err := s.encrypt(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("encrypt cloud credential: %w", err)
	}
	cred := &domaincloud.Credential{
		Scope:            domaincloud.ScopePlatform,
		Provider:         provider,
		CredentialType:   credentialType,
		EncryptedPayload: encrypted,
		KeyLast4:         payload.lastFour(),
		Label:            label,
	}
	if err := s.repo.Create(ctx, cred); err != nil {
		return nil, fmt.Errorf("create cloud credential: %w", err)
	}
	return toStatus(cred), nil
}

// Resolve returns the decrypted payload for a stored credential -- called
// by cluster-provisioner immediately before starting a Terraform Job, and
// never cached or persisted anywhere outside that one call.
func (s *Service) Resolve(ctx context.Context, id uuid.UUID) (*Payload, error) {
	cred, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, ports.ErrCloudCredentialNotFound) {
			return nil, ports.ErrCloudCredentialNotFound
		}
		return nil, fmt.Errorf("look up cloud credential: %w", err)
	}
	raw, err := s.decrypt(ctx, cred.EncryptedPayload)
	if err != nil {
		return nil, fmt.Errorf("decrypt cloud credential: %w", err)
	}
	var payload Payload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("unmarshal cloud credential payload: %w", err)
	}
	return &payload, nil
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	return s.repo.Delete(ctx, id)
}

func toStatus(c *domaincloud.Credential) *Status {
	return &Status{
		ID:             c.ID,
		Provider:       c.Provider,
		CredentialType: c.CredentialType,
		Label:          c.Label,
		KeyLast4:       c.KeyLast4,
	}
}

// cryptoKeyID is passed to CryptoService.Encrypt/Decrypt but ignored by its
// current single-master-key implementation -- matches
// application/aicredential's identical convention.
var cryptoKeyID uuid.UUID

func (s *Service) encrypt(ctx context.Context, plaintext []byte) ([]byte, error) {
	return s.crypto.Encrypt(ctx, plaintext, cryptoKeyID)
}

func (s *Service) decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	return s.crypto.Decrypt(ctx, ciphertext, cryptoKeyID)
}
