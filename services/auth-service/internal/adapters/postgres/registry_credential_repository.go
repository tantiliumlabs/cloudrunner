package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/registry"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type RegistryCredentialRepository struct {
	db *bun.DB
}

func NewRegistryCredentialRepository(db *bun.DB) ports.RegistryCredentialRepository {
	return &RegistryCredentialRepository{db: db}
}

func (repository *RegistryCredentialRepository) Create(ctx context.Context, cred *registry.RegistryCredential) error {
	_, err := repository.db.NewInsert().Model(cred).Exec(ctx)
	return err
}

func (repository *RegistryCredentialRepository) GetByTenantID(ctx context.Context, tenantID uuid.UUID) (*registry.RegistryCredential, error) {
	cred := new(registry.RegistryCredential)
	err := repository.db.NewSelect().
		Model(cred).
		Where("tenant_id = ?", tenantID).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrRegistryCredentialNotFound
		}
		return nil, err
	}
	return cred, nil
}

func (repository *RegistryCredentialRepository) GetByUsername(ctx context.Context, username string) (*registry.RegistryCredential, error) {
	cred := new(registry.RegistryCredential)
	err := repository.db.NewSelect().
		Model(cred).
		Where("push_username = ? OR pull_username = ?", username, username).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrRegistryCredentialNotFound
		}
		return nil, err
	}
	return cred, nil
}
