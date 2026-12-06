package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type CloudSpaceRepository struct {
	db *bun.DB
}

func NewCloudSpaceRepository(db *bun.DB) ports.CloudSpaceRepository {
	return &CloudSpaceRepository{db: db}
}

func (repository *CloudSpaceRepository) Create(ctx context.Context, space *cloudspace.CloudSpace) error {
	// Callers that predate the settings columns leave them empty; fill the
	// defaults here so every insert path satisfies the NOT NULL columns.
	space.ApplyDefaults()
	_, err := repository.db.NewInsert().Model(space).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *CloudSpaceRepository) GetByID(ctx context.Context, id uuid.UUID) (*cloudspace.CloudSpace, error) {
	cloudSpaceEntity := new(cloudspace.CloudSpace)
	err := repository.db.NewSelect().Model(cloudSpaceEntity).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrCloudNotFound
		}
		return nil, err
	}
	return cloudSpaceEntity, nil
}

func (repository *CloudSpaceRepository) List(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	var spaces []*cloudspace.CloudSpace
	err := repository.db.NewSelect().Model(&spaces).Limit(limit).Offset(offset).Scan(ctx)
	return spaces, err
}

func (repository *CloudSpaceRepository) Update(ctx context.Context, space *cloudspace.CloudSpace) error {
	space.ApplyDefaults()
	_, err := repository.db.NewUpdate().Model(space).WherePK().Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *CloudSpaceRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().Model((*cloudspace.CloudSpace)(nil)).Where("id = ?", id).Exec(ctx)
	return err
}

func (repository *CloudSpaceRepository) ListWithBudget(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	var spaces []*cloudspace.CloudSpace
	err := repository.db.NewSelect().
		Model(&spaces).
		Where("budget_cap_cents > 0").
		Where("tenant_id IS NOT NULL").
		Order("id").
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return spaces, err
}

func (repository *CloudSpaceRepository) ListByTenantID(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	var spaces []*cloudspace.CloudSpace
	err := repository.db.NewSelect().
		Model(&spaces).
		Where("tenant_id = ?", tenantID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return spaces, err
}

func (repository *CloudSpaceRepository) CountByTenantID(ctx context.Context, tenantID uuid.UUID) (int, error) {
	return repository.db.NewSelect().
		Model((*cloudspace.CloudSpace)(nil)).
		Where("tenant_id = ?", tenantID).
		Count(ctx)
}

func (repository *CloudSpaceRepository) SetDefault(ctx context.Context, cloudSpaceID, tenantID uuid.UUID) error {
	return repository.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewUpdate().
			Model((*cloudspace.CloudSpace)(nil)).
			Set("is_default = false").
			Where("tenant_id = ? AND is_default = true", tenantID).
			Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewUpdate().
			Model((*cloudspace.CloudSpace)(nil)).
			Set("is_default = true").
			Where("id = ?", cloudSpaceID).
			Exec(ctx)
		return err
	})
}

func (repository *CloudSpaceRepository) GetDefaultForTenant(ctx context.Context, tenantID uuid.UUID) (*cloudspace.CloudSpace, error) {
	cs := new(cloudspace.CloudSpace)
	err := repository.db.NewSelect().Model(cs).Where("tenant_id = ? AND is_default = true", tenantID).Limit(1).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return cs, nil
}
