package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
)

type SecurityRepository interface {
	UpsertReport(ctx context.Context, report *domain.SecurityPostureReport) error
	GetLatestReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error)
	GetHistoricalReports(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.SecurityPostureReport, error)
	GetTrendPoints(ctx context.Context, clusterID string, start, end time.Time) ([]domain.ScoreTrendPoint, error)
}
