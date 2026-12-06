package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/core/domain"
)

type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) SaveReport(ctx context.Context, report *domain.RCAReport) error {
	if report.ID == "" {
		report.ID = uuid.New().String()
	}
	if report.GeneratedAt.IsZero() {
		report.GeneratedAt = time.Now().UTC()
	}
	if report.Evidence == nil {
		report.Evidence = []domain.Evidence{}
	}
	_, err := r.db.NewInsert().Model(report).Exec(ctx)
	return err
}

func (r *Repository) GetReport(ctx context.Context, id string) (*domain.RCAReport, error) {
	report := new(domain.RCAReport)
	err := r.db.NewSelect().Model(report).Where("id = ?", id).Scan(ctx)
	return report, err
}

func (r *Repository) GetReportByIncident(ctx context.Context, incidentID string) (*domain.RCAReport, error) {
	report := new(domain.RCAReport)
	err := r.db.NewSelect().Model(report).Where("incident_id = ?", incidentID).
		OrderExpr("generated_at DESC").Limit(1).Scan(ctx)
	return report, err
}

func (r *Repository) ListChanges(ctx context.Context, clusterID string, limit int) ([]domain.ChangeEvent, error) {
	var events []domain.ChangeEvent
	q := r.db.NewSelect().Model(&events).OrderExpr("occurred_at DESC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Scan(ctx)
	return events, err
}
