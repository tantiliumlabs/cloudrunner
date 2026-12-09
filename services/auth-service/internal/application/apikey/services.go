package apikey

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type Service struct {
	repo      ports.APIKeyRepository
	cryptoSvc ports.CryptoService
}

func NewService(repo ports.APIKeyRepository, cryptoSvc ports.CryptoService) *Service {
	return &Service{repo: repo, cryptoSvc: cryptoSvc}
}

type CreateAPIKeyRequest struct {
	UserID    uuid.UUID
	Name      string
	Scopes    []string
	ExpiresIn *time.Duration
}

type CreateAPIKeyResponse struct {
	Key    string
	Prefix string
	ID     uuid.UUID
}

func (service *Service) CreateAPIKey(ctx context.Context, req CreateAPIKeyRequest) (*CreateAPIKeyResponse, error) {
	// Generate API key
	key, hash, err := service.cryptoSvc.GenerateAPIKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}

	var expiresAt *time.Time
	if req.ExpiresIn != nil {
		expiresAtValue := time.Now().Add(*req.ExpiresIn)
		expiresAt = &expiresAtValue
	}

	apiKeyEntity := &apikey.APIKey{
		UserID:    req.UserID,
		Name:      req.Name,
		KeyHash:   hash,
		Prefix:    key[:8],
		Scopes:    req.Scopes,
		ExpiresAt: expiresAt,
	}

	if err := service.repo.Create(ctx, apiKeyEntity); err != nil {
		return nil, fmt.Errorf("failed to create API key: %w", err)
	}

	return &CreateAPIKeyResponse{
		Key:    key,
		Prefix: apiKeyEntity.Prefix,
		ID:     apiKeyEntity.ID,
	}, nil
}

func (service *Service) ValidateAPIKey(ctx context.Context, key string) (*apikey.APIKey, error) {
	hash, err := service.cryptoSvc.Hash(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("failed to hash key: %w", err)
	}

	apiKeyEntity, err := service.repo.GetByHash(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("invalid API key")
	}

	if apiKeyEntity.IsExpired() || apiKeyEntity.IsRevoked() {
		return nil, fmt.Errorf("API key is expired or revoked")
	}

	// Update last used
	now := time.Now()
	apiKeyEntity.LastUsedAt = &now
	if err := service.repo.Update(ctx, apiKeyEntity); err != nil {
		return nil, err
	}

	return apiKeyEntity, nil
}

// ErrKeyNotOwned is returned when a user tries to revoke a key that isn't theirs.
var ErrKeyNotOwned = errors.New("api key not found")

// RevokeAPIKey revokes id only if it belongs to userID.
func (service *Service) RevokeAPIKey(ctx context.Context, id, userID uuid.UUID) error {
	keys, err := service.repo.GetByUserID(ctx, userID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.ID == id {
			return service.repo.Revoke(ctx, id)
		}
	}
	return ErrKeyNotOwned
}

func (service *Service) ListAPIKeys(ctx context.Context, userID uuid.UUID) ([]*apikey.APIKey, error) {
	return service.repo.GetByUserID(ctx, userID)
}
