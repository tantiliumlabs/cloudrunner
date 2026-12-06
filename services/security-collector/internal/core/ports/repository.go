package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
)

// SecurityPostureRepository defines the interface for persisting security posture data
// and retrieving historical trend points.
type SecurityPostureRepository interface {
	SavePostureReport(ctx context.Context, report *domain.SecurityPostureReport) error
	GetLatestPostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error)
	GetPostureReportByID(ctx context.Context, reportID string) (*domain.SecurityPostureReport, error)
	GetPostureReportsByCluster(ctx context.Context, clusterID string, limit int) ([]*domain.SecurityPostureReport, error)
	GetPostureReportsByTimeRange(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]*domain.SecurityPostureReport, error)
	GetPostureScoreTrend(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]domain.ScoreTrendPoint, error)
	DeletePostureReport(ctx context.Context, reportID string) error
	Close() error
}
