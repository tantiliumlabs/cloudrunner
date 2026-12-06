package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudcredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type CloudCredentialRepository struct {
	db *bun.DB
}

func NewCloudCredentialRepository(db *bun.DB) ports.CloudCredentialRepository {
	return &CloudCredentialRepository{db: db}
}

func (repository *CloudCredentialRepository) GetByID(ctx context.Context, id uuid.UUID) (*cloudcredential.Credential, error) {
	cred := new(cloudcredential.Credential)
	err := repository.db.NewSelect().
		Model(cred).
		Where("id = ?", id).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrCloudCredentialNotFound
		}
		return nil, err
	}
	return cred, nil
}

func (repository *CloudCredentialRepository) List(ctx context.Context, provider string) ([]*cloudcredential.Credential, error) {
	var creds []*cloudcredential.Credential
	// The super-admin list shows platform credentials only; tenant
	// credentials belong to their tenant and are listed per tenant.
	query := repository.db.NewSelect().Model(&creds).
		Where("scope = ?", cloudcredential.ScopePlatform).
		Order("created_at DESC")
	if provider != "" {
		query = query.Where("provider = ?", provider)
	}
	if err := query.Scan(ctx); err != nil {
		return nil, err
	}
	return creds, nil
}

func (repository *CloudCredentialRepository) Create(ctx context.Context, cred *cloudcredential.Credential) error {
	_, err := repository.db.NewInsert().Model(cred).Exec(ctx)
	return err
}

func (repository *CloudCredentialRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*cloudcredential.Credential)(nil)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}
