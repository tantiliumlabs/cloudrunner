package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/ports"
)

type Repository struct {
	db *bun.DB
}

func NewRepository(db *bun.DB) ports.ProvisionJobRepository {
	return &Repository{db: db}
}

func (r *Repository) Create(ctx context.Context, job *domain.ProvisionJob) error {
	_, err := r.db.NewInsert().Model(job).Exec(ctx)
	if err != nil {
		return fmt.Errorf("insert provision job: %w", err)
	}
	return nil
}

func (r *Repository) GetByID(ctx context.Context, id string) (*domain.ProvisionJob, error) {
	job := new(domain.ProvisionJob)
	err := r.db.NewSelect().Model(job).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("provision job %s not found", id)
		}
		return nil, err
	}
	return job, nil
}

func (r *Repository) Update(ctx context.Context, job *domain.ProvisionJob) error {
	job.UpdatedAt = time.Now().UTC()
	_, err := r.db.NewUpdate().Model(job).WherePK().Exec(ctx)
	return err
}
