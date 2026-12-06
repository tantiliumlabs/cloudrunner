package services

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
)

// AnomalyService handles anomaly event storage and querying.
type AnomalyService struct {
	repo ports.AnomalyRepository
}

func NewAnomalyService(repo ports.AnomalyRepository) *AnomalyService {
	return &AnomalyService{repo: repo}
}

func (s *AnomalyService) RecordEvent(ctx context.Context, event *domain.AnomalyEvent) error {
	if event.DetectedAt.IsZero() {
		event.DetectedAt = time.Now().UTC()
	}
	return s.repo.SaveEvent(ctx, event)
}

func (s *AnomalyService) ListEvents(ctx context.Context, clusterID, namespace, severity string, start, end time.Time, limit int) ([]domain.AnomalyEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return s.repo.ListEvents(ctx, clusterID, namespace, severity, start, end, limit)
}

func (s *AnomalyService) GetEvent(ctx context.Context, id string) (*domain.AnomalyEvent, error) {
	return s.repo.GetEvent(ctx, id)
}

func (s *AnomalyService) Acknowledge(ctx context.Context, id string) error {
	return s.repo.AcknowledgeEvent(ctx, id)
}

func (s *AnomalyService) GetStats(ctx context.Context, clusterID string) (*domain.AnomalyStats, error) {
	return s.repo.GetStats(ctx, clusterID)
}

func (s *AnomalyService) CreateAlertRule(ctx context.Context, rule *domain.AlertRule) error {
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now().UTC()
	}
	return s.repo.SaveAlertRule(ctx, rule)
}

func (s *AnomalyService) ListAlertRules(ctx context.Context, clusterID string) ([]domain.AlertRule, error) {
	return s.repo.ListAlertRules(ctx, clusterID)
}

func (s *AnomalyService) GetAlertRule(ctx context.Context, id string) (*domain.AlertRule, error) {
	return s.repo.GetAlertRule(ctx, id)
}

func (s *AnomalyService) UpdateAlertRule(ctx context.Context, rule *domain.AlertRule) error {
	return s.repo.UpdateAlertRule(ctx, rule)
}

func (s *AnomalyService) DeleteAlertRule(ctx context.Context, id string) error {
	return s.repo.DeleteAlertRule(ctx, id)
}

func (s *AnomalyService) ListRemediations(ctx context.Context, clusterID string, limit int) ([]domain.RemediationLog, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.repo.ListRemediations(ctx, clusterID, limit)
}
