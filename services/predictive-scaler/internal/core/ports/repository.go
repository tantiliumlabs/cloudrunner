package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
)

// Repository is the storage port for predictive-scaler data.
type Repository interface {
	// Metric series
	AppendMetricSeries(ctx context.Context, pts []domain.MetricSeries) error
	QueryMetricSeries(ctx context.Context, clusterID, namespace, workload, metric string, start, end time.Time) ([]domain.MetricSeries, error)

	// Forecasts
	SaveForecast(ctx context.Context, f *domain.Forecast) error
	ListForecasts(ctx context.Context, clusterID, namespace, workload string) ([]domain.Forecast, error)

	// Scaling decisions
	SaveDecision(ctx context.Context, d *domain.ScalingDecision) error
	ListDecisions(ctx context.Context, clusterID string, status domain.DecisionStatus) ([]domain.ScalingDecision, error)
	GetDecision(ctx context.Context, id string) (*domain.ScalingDecision, error)
	UpdateDecision(ctx context.Context, d *domain.ScalingDecision) error
}
