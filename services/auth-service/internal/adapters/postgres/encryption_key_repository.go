package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/encryption"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type EncryptionKeyRepository struct {
	db *bun.DB
}

func NewEncryptionKeyRepository(db *bun.DB) ports.EncryptionKeyRepository {
	return &EncryptionKeyRepository{db: db}
}

func (repository *EncryptionKeyRepository) Create(ctx context.Context, key *encryption.EncryptionKey) error {
	_, err := repository.db.NewInsert().Model(key).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *EncryptionKeyRepository) GetByID(ctx context.Context, id uuid.UUID) (*encryption.EncryptionKey, error) {
	key := new(encryption.EncryptionKey)
	err := repository.db.NewSelect().
		Model(key).
		Where("id = ?", id).
		Scan(ctx)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrNotFound
		}
		return nil, err
	}
	return key, nil
}

func (repository *EncryptionKeyRepository) GetByName(ctx context.Context, name string) (*encryption.EncryptionKey, error) {
	key := new(encryption.EncryptionKey)
	err := repository.db.NewSelect().
		Model(key).
		Where("name = ?", name).
		Scan(ctx)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrNotFound
		}
		return nil, err
	}
	return key, nil
}

func (repository *EncryptionKeyRepository) GetActive(ctx context.Context) ([]*encryption.EncryptionKey, error) {
	var keys []*encryption.EncryptionKey
	err := repository.db.NewSelect().
		Model(&keys).
		Where("is_active = ?", true).
		Where("(expires_at IS NULL OR expires_at > ?)", time.Now()).
		Scan(ctx)
	return keys, err
}

func (repository *EncryptionKeyRepository) Update(ctx context.Context, key *encryption.EncryptionKey) error {
	_, err := repository.db.NewUpdate().Model(key).WherePK().Exec(ctx)
	return err
}

func (repository *EncryptionKeyRepository) Rotate(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	_, err := repository.db.NewUpdate().
		Model((*encryption.EncryptionKey)(nil)).
		Set("is_active = ?", false).
		Set("rotated_at = ?", now).
		Where("id = ?", id).
		Exec(ctx)
	return err
}
