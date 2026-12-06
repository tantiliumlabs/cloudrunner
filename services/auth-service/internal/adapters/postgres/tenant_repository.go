package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type TenantRepository struct {
	db *bun.DB
}

func NewTenantRepository(db *bun.DB) ports.TenantRepository {
	return &TenantRepository{db: db}
}

func (repository *TenantRepository) Create(ctx context.Context, t *tenant.Tenant) error {
	_, err := repository.db.NewInsert().Model(t).Exec(ctx)
	return err
}

func (repository *TenantRepository) GetByID(ctx context.Context, id uuid.UUID) (*tenant.Tenant, error) {
	t := new(tenant.Tenant)
	err := repository.db.NewSelect().Model(t).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrTenantNotFound
		}
		return nil, err
	}
	return t, nil
}

func (repository *TenantRepository) List(ctx context.Context, limit, offset int) ([]*tenant.Tenant, error) {
	var tenants []*tenant.Tenant
	err := repository.db.NewSelect().Model(&tenants).Limit(limit).Offset(offset).Scan(ctx)
	return tenants, err
}

func (repository *TenantRepository) Update(ctx context.Context, t *tenant.Tenant) error {
	_, err := repository.db.NewUpdate().Model(t).WherePK().Exec(ctx)
	return err
}

func (repository *TenantRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().Model((*tenant.Tenant)(nil)).Where("id = ?", id).Exec(ctx)
	return err
}
