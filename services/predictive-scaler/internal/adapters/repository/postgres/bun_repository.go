package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
	"github.com/uptrace/bun"
)

// Repository implements ports.Repository using bun ORM.
type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

// ─── MetricSeries ─────────────────────────────────────────────────────────────

func (r *Repository) AppendMetricSeries(ctx context.Context, pts []domain.MetricSeries) error {
	if len(pts) == 0 {
		return nil
	}
	_, err := r.db.NewInsert().Model(&pts).Exec(ctx)
	return err
}

func (r *Repository) QueryMetricSeries(ctx context.Context, clusterID, namespace, workload, metric string, start, end time.Time) ([]domain.MetricSeries, error) {
	var series []domain.MetricSeries
	q := r.db.NewSelect().Model(&series).OrderExpr("timestamp ASC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if workload != "" {
		q = q.Where("workload = ?", workload)
	}
	if metric != "" {
		q = q.Where("metric = ?", metric)
	}
	if !start.IsZero() {
		q = q.Where("timestamp >= ?", start)
	}
	if !end.IsZero() {
		q = q.Where("timestamp <= ?", end)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("query series: %w", err)
	}
	return series, nil
}

// ─── Forecasts ────────────────────────────────────────────────────────────────

// forecastRow is a helper for storing JSONB points with bun.
type forecastRow struct {
	bun.BaseModel `bun:"table:predictor.forecasts"`
	domain.Forecast
	PointsJSON []byte `bun:"points"`
}

func (r *Repository) SaveForecast(ctx context.Context, f *domain.Forecast) error {
	pointsJSON, err := json.Marshal(f.Points)
	if err != nil {
		return err
	}
	row := &forecastRow{Forecast: *f, PointsJSON: pointsJSON}
	row.Points = nil
	_, err = r.db.NewInsert().Model(row).Exec(ctx)
	return err
}

func (r *Repository) ListForecasts(ctx context.Context, clusterID, namespace, workload string) ([]domain.Forecast, error) {
	var rows []struct {
		domain.Forecast
		PointsJSON []byte `bun:"points"`
	}
	q := r.db.NewSelect().TableExpr("predictor.forecasts").
		ColumnExpr("*").
		OrderExpr("generated_at DESC").
		Limit(50)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if workload != "" {
		q = q.Where("workload = ?", workload)
	}
	if err := q.Scan(ctx, &rows); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	forecasts := make([]domain.Forecast, len(rows))
	for i, row := range rows {
		forecasts[i] = row.Forecast
		if len(row.PointsJSON) > 0 {
			_ = json.Unmarshal(row.PointsJSON, &forecasts[i].Points)
		}
	}
	return forecasts, nil
}

// ─── ScalingDecisions ─────────────────────────────────────────────────────────

func (r *Repository) SaveDecision(ctx context.Context, d *domain.ScalingDecision) error {
	_, err := r.db.NewInsert().Model(d).Exec(ctx)
	return err
}

func (r *Repository) ListDecisions(ctx context.Context, clusterID string, status domain.DecisionStatus) ([]domain.ScalingDecision, error) {
	var decisions []domain.ScalingDecision
	q := r.db.NewSelect().Model(&decisions).OrderExpr("created_at DESC").Limit(100)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return decisions, nil
}

func (r *Repository) GetDecision(ctx context.Context, id string) (*domain.ScalingDecision, error) {
	d := new(domain.ScalingDecision)
	if err := r.db.NewSelect().Model(d).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return d, nil
}

func (r *Repository) UpdateDecision(ctx context.Context, d *domain.ScalingDecision) error {
	_, err := r.db.NewUpdate().Model(d).WherePK().Exec(ctx)
	return err
}
