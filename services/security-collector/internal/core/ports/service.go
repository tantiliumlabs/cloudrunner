package ports

import (
	"context"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
	"time"
)

// CollectorService defines the interface for the collector service.
type CollectorService interface {
	IngestTrivyReport(ctx context.Context, clusterID string, reportJSON []byte) error
	IngestKyvernoReport(ctx context.Context, clusterID string, reportJSON []byte) error
	IngestFalcoEvent(ctx context.Context, clusterID string, eventJSON []byte) error
	IngestKubeBenchReport(ctx context.Context, clusterID string, reportJSON []byte) error
	IngestGenericReport(ctx context.Context, clusterID, reportType string, reportJSON []byte) error
	GetLatestPostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error)
	GetPostureTrend(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]domain.ScoreTrendPoint, error)
}
