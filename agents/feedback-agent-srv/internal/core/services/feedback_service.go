package services

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/ports"
)

// actionMetricMap maps action types to the metric they affect,
// used to derive which analysis threshold to adjust.
var actionMetricMap = map[string]string{
	"scale_deployment": "cpu_usage_pct",
	"restart_pod":      "crash_loop_count",
	"cordon_node":      "memory_usage_pct",
	"notify":           "health_score",
}

type FeedbackService struct {
	repo      ports.OutcomeRepository
	publisher ports.FeedbackPublisher
}

func NewFeedbackService(repo ports.OutcomeRepository, publisher ports.FeedbackPublisher) *FeedbackService {
	return &FeedbackService{repo: repo, publisher: publisher}
}

func (s *FeedbackService) ProcessOutcome(ctx context.Context, outcome *domain.ActionOutcome) error {
	rec := &domain.OutcomeRecord{
		ID:         uuid.New().String(),
		ClusterID:  outcome.ClusterID,
		RequestID:  outcome.RequestID,
		DecisionID: outcome.DecisionID,
		ActionType: outcome.ActionType,
		TargetKind: outcome.TargetKind,
		TargetName: outcome.TargetName,
		Namespace:  outcome.Namespace,
		Status:     outcome.Status,
		Error:      outcome.Error,
		ExecutedAt: outcome.ExecutedAt,
		CreatedAt:  time.Now().UTC(),
	}
	if err := s.repo.Save(ctx, rec); err != nil {
		slog.Warn("save outcome record", "err", err)
	}

	// Derive feedback signal from action status
	metric, ok := actionMetricMap[outcome.ActionType]
	if !ok {
		return nil
	}

	sig := &domain.FeedbackSignal{
		ClusterID: outcome.ClusterID,
		Metric:    metric,
		Magnitude: 1.0,
	}
	effective := outcome.Status == "success"
	now := time.Now().UTC()
	rec.Effective = &effective
	rec.ValidatedAt = &now
	_ = s.repo.MarkEffective(ctx, rec.RequestID, effective)

	if effective {
		sig.Signal = "reinforcement" // action worked — lower threshold (be more sensitive)
	} else {
		sig.Signal = "correction" // action failed or error — raise threshold (reduce noise)
	}

	if s.publisher != nil {
		if err := s.publisher.Publish(ctx, sig); err != nil {
			slog.Warn("publish feedback signal", "err", err)
		}
	}
	return nil
}

func (s *FeedbackService) ListOutcomes(ctx context.Context, clusterID string, limit int) ([]*domain.OutcomeRecord, error) {
	return s.repo.List(ctx, clusterID, limit)
}
