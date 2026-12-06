package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/ports"
)

type Repository struct {
	db *bun.DB
}

func NewRepository(db *bun.DB) ports.ScaffoldJobRepository {
	return &Repository{db: db}
}

func (r *Repository) Create(ctx context.Context, job *domain.ScaffoldJob) error {
	_, err := r.db.NewInsert().Model(job).Exec(ctx)
	if err != nil {
		return fmt.Errorf("insert scaffold job: %w", err)
	}
	return nil
}

func (r *Repository) GetByID(ctx context.Context, id string) (*domain.ScaffoldJob, error) {
	job := new(domain.ScaffoldJob)
	err := r.db.NewSelect().Model(job).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("scaffold job %s not found", id)
		}
		return nil, err
	}
	return job, nil
}

func (r *Repository) Update(ctx context.Context, job *domain.ScaffoldJob) error {
	job.UpdatedAt = time.Now().UTC()
	_, err := r.db.NewUpdate().Model(job).WherePK().Exec(ctx)
	return err
}
