package services

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/pkg/forecasting"
)

// ForecastingService generates and stores Holt-Winters forecasts.
type ForecastingService struct {
	repo        ports.Repository
	horizonMins int
}

func NewForecastingService(repo ports.Repository, horizonMins int) *ForecastingService {
	if horizonMins <= 0 {
		horizonMins = 60
	}
	return &ForecastingService{repo: repo, horizonMins: horizonMins}
}

// IngestMetrics stores new metric observations.
func (s *ForecastingService) IngestMetrics(ctx context.Context, pts []domain.MetricSeries) error {
	for i := range pts {
		if pts[i].ID == "" {
			pts[i].ID = uuid.New().String()
		}
		if pts[i].Timestamp.IsZero() {
			pts[i].Timestamp = time.Now().UTC()
		}
	}
	return s.repo.AppendMetricSeries(ctx, pts)
}

// GenerateForecast runs Holt-Winters on the stored series and persists the result.
func (s *ForecastingService) GenerateForecast(ctx context.Context, clusterID, namespace, workload, metric string) (*domain.Forecast, error) {
	start := time.Now().UTC().Add(-48 * time.Hour)
	end := time.Now().UTC()

	series, err := s.repo.QueryMetricSeries(ctx, clusterID, namespace, workload, metric, start, end)
	if err != nil {
		return nil, fmt.Errorf("query series: %w", err)
	}

	horizonSteps := s.horizonMins // one step per minute for simplicity
	points, confidence, err := forecasting.HoltWinters(series, horizonSteps, 0.3, 0.1)
	if err != nil {
		return nil, fmt.Errorf("forecast: %w", err)
	}

	f := &domain.Forecast{
		ID:          uuid.New().String(),
		ClusterID:   clusterID,
		Namespace:   namespace,
		Workload:    workload,
		Metric:      metric,
		Algorithm:   "holt_winters",
		Points:      points,
		Confidence:  confidence,
		HorizonMins: s.horizonMins,
		GeneratedAt: time.Now().UTC(),
	}

	if err := s.repo.SaveForecast(ctx, f); err != nil {
		log.Printf("[forecast] save error: %v", err)
	}
	return f, nil
}

// ListForecasts returns recent forecasts optionally filtered by workload.
func (s *ForecastingService) ListForecasts(ctx context.Context, clusterID, namespace, workload string) ([]domain.Forecast, error) {
	return s.repo.ListForecasts(ctx, clusterID, namespace, workload)
}
