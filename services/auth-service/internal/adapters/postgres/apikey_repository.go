package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type APIKeyRepository struct {
	db *bun.DB
}

func NewAPIKeyRepository(db *bun.DB) ports.APIKeyRepository {
	return &APIKeyRepository{db: db}
}

func (repository *APIKeyRepository) Create(ctx context.Context, apiKeyEntity *apikey.APIKey) error {
	_, err := repository.db.NewInsert().Model(apiKeyEntity).Exec(ctx)
	return err
}

func (repository *APIKeyRepository) GetByHash(ctx context.Context, keyHash string) (*apikey.APIKey, error) {
	apiKeyEntity := new(apikey.APIKey)
	err := repository.db.NewSelect().
		Model(apiKeyEntity).
		Where("key_hash = ?", keyHash).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrAPIKeyNotFound
		}
		return nil, err
	}

	// Check if key is expired or revoked
	if apiKeyEntity.IsExpired() {
		return nil, ports.ErrTokenExpired
	}
	if apiKeyEntity.IsRevoked() {
		return nil, ports.ErrTokenRevoked
	}

	return apiKeyEntity, nil
}

func (repository *APIKeyRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*apikey.APIKey, error) {
	var keys []*apikey.APIKey
	err := repository.db.NewSelect().
		Model(&keys).
		Where("user_id = ?", userID).
		Where("revoked_at IS NULL").
		Scan(ctx)
	return keys, err
}

func (repository *APIKeyRepository) Update(ctx context.Context, apiKeyEntity *apikey.APIKey) error {
	_, err := repository.db.NewUpdate().Model(apiKeyEntity).WherePK().Exec(ctx)
	return err
}

func (repository *APIKeyRepository) Revoke(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	_, err := repository.db.NewUpdate().
		Model((*apikey.APIKey)(nil)).
		Set("revoked_at = ?", now).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (repository *APIKeyRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*apikey.APIKey)(nil)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}
