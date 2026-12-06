package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/ports"
)

type SLORepository struct {
	db *bun.DB
}

func NewSLORepository(db *bun.DB) *SLORepository {
	return &SLORepository{db: db}
}

func (r *SLORepository) Save(ctx context.Context, slo *domain.SLO) error {
	if _, err := r.db.NewInsert().Model(slo).Exec(ctx); err != nil {
		return fmt.Errorf("save slo: %w", err)
	}
	return nil
}

func (r *SLORepository) Get(ctx context.Context, id string) (*domain.SLO, error) {
	slo := new(domain.SLO)
	err := r.db.NewSelect().Model(slo).Where("id = ?", id).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrNotFound
	}
	return slo, err
}

func (r *SLORepository) List(ctx context.Context, namespace string) ([]domain.SLO, error) {
	var slos []domain.SLO
	q := r.db.NewSelect().Model(&slos).OrderExpr("service, name")
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	err := q.Scan(ctx)
	return slos, err
}

func (r *SLORepository) Update(ctx context.Context, slo *domain.SLO) error {
	res, err := r.db.NewUpdate().Model(slo).WherePK().Exec(ctx)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ports.ErrNotFound
	}
	return nil
}

func (r *SLORepository) Delete(ctx context.Context, id string) error {
	_, err := r.db.NewDelete().Model((*domain.SLO)(nil)).Where("id = ?", id).Exec(ctx)
	return err
}

func (r *SLORepository) RecordEvaluations(ctx context.Context, evals []domain.Evaluation) error {
	if len(evals) == 0 {
		return nil
	}
	_, err := r.db.NewInsert().Model(&evals).On("CONFLICT (slo_id, hour) DO NOTHING").Exec(ctx)
	return err
}

func (r *SLORepository) Evaluations(ctx context.Context, sloID string, from time.Time) ([]domain.Evaluation, error) {
	var out []domain.Evaluation
	err := r.db.NewSelect().Model(&out).Where("slo_id = ? AND hour >= ?", sloID, from.UTC()).OrderExpr("hour").Scan(ctx)
	return out, err
}

func (r *SLORepository) MarkAlert(ctx context.Context, sloID, severity string, periodStart time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO slos.slo_alerts_sent (slo_id, severity, period_start) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, sloID, severity, periodStart.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
