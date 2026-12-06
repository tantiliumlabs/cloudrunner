package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

// AnomalyRepository is the storage port for anomaly data.
type AnomalyRepository interface {
	SaveEvent(ctx context.Context, event *domain.AnomalyEvent) error
	ListEvents(ctx context.Context, clusterID, namespace, severity string, start, end time.Time, limit int) ([]domain.AnomalyEvent, error)
	GetEvent(ctx context.Context, id string) (*domain.AnomalyEvent, error)
	AcknowledgeEvent(ctx context.Context, id string) error
	GetStats(ctx context.Context, clusterID string) (*domain.AnomalyStats, error)

	SaveAlertRule(ctx context.Context, rule *domain.AlertRule) error
	ListAlertRules(ctx context.Context, clusterID string) ([]domain.AlertRule, error)
	GetAlertRule(ctx context.Context, id string) (*domain.AlertRule, error)
	UpdateAlertRule(ctx context.Context, rule *domain.AlertRule) error
	DeleteAlertRule(ctx context.Context, id string) error

	SaveRemediation(ctx context.Context, log *domain.RemediationLog) error
	ListRemediations(ctx context.Context, clusterID string, limit int) ([]domain.RemediationLog, error)
	GetRemediation(ctx context.Context, id string) (*domain.RemediationLog, error)
	UpdateRemediation(ctx context.Context, log *domain.RemediationLog) error
}
