package services

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/ports"
)

// ScalingService evaluates forecasts and manages scaling decisions.
type ScalingService struct {
	repo   ports.Repository
	scaler ports.Scaler
}

func NewScalingService(repo ports.Repository, scaler ports.Scaler) *ScalingService {
	return &ScalingService{repo: repo, scaler: scaler}
}

// CreateDecision derives a scaling recommendation from a forecast.
// It projects the peak predicted value and recommends replicas to handle that load.
func (s *ScalingService) CreateDecision(ctx context.Context, f *domain.Forecast) (*domain.ScalingDecision, error) {
	if len(f.Points) == 0 {
		return nil, fmt.Errorf("forecast has no points")
	}

	// Find peak predicted value in the forecast horizon.
	peakValue := f.Points[0].Value
	for _, p := range f.Points {
		if p.Value > peakValue {
			peakValue = p.Value
		}
	}

	var currentReplicas int32 = 1
	if s.scaler != nil {
		if r, err := s.scaler.GetCurrentReplicas(ctx, f.Namespace, f.Workload); err == nil {
			currentReplicas = r
		}
	}

	// Simple replica recommendation: scale up by 1 if peak > 80% of capacity,
	// scale down by 1 if peak < 30% and currentReplicas > 1.
	recommendReplicas := currentReplicas
	reason := "no scaling needed"

	switch {
	case f.Metric == "cpu_usage_pct" && peakValue > 80:
		recommendReplicas = currentReplicas + 1
		reason = fmt.Sprintf("predicted CPU peak %.1f%% exceeds 80%% threshold", peakValue)
	case f.Metric == "memory_usage_pct" && peakValue > 85:
		recommendReplicas = currentReplicas + 1
		reason = fmt.Sprintf("predicted memory peak %.1f%% exceeds 85%% threshold", peakValue)
	case peakValue < 30 && currentReplicas > 1:
		recommendReplicas = currentReplicas - 1
		reason = fmt.Sprintf("predicted peak %.1f%% allows scale-down", peakValue)
	}

	d := &domain.ScalingDecision{
		ID:                uuid.New().String(),
		ForecastID:        f.ID,
		ClusterID:         f.ClusterID,
		Namespace:         f.Namespace,
		Workload:          f.Workload,
		CurrentReplicas:   currentReplicas,
		RecommendReplicas: recommendReplicas,
		Reason:            reason,
		Confidence:        f.Confidence,
		Status:            domain.DecisionPending,
		CreatedAt:         time.Now().UTC(),
	}

	if err := s.repo.SaveDecision(ctx, d); err != nil {
		return nil, fmt.Errorf("save decision: %w", err)
	}
	return d, nil
}

// ListDecisions returns scaling decisions filtered by status.
func (s *ScalingService) ListDecisions(ctx context.Context, clusterID string, status domain.DecisionStatus) ([]domain.ScalingDecision, error) {
	return s.repo.ListDecisions(ctx, clusterID, status)
}

// ApproveDecision executes the scaling action and marks the decision applied.
func (s *ScalingService) ApproveDecision(ctx context.Context, id string) (*domain.ScalingDecision, error) {
	d, err := s.repo.GetDecision(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get decision: %w", err)
	}
	if d.Status != domain.DecisionPending {
		return nil, fmt.Errorf("decision is not pending (current status: %s)", d.Status)
	}

	if s.scaler != nil && d.RecommendReplicas != d.CurrentReplicas {
		if scaleErr := s.scaler.ScaleDeployment(ctx, d.Namespace, d.Workload, d.RecommendReplicas); scaleErr != nil {
			log.Printf("[scaling] scale error for %s/%s: %v", d.Namespace, d.Workload, scaleErr)
			d.Status = domain.DecisionRejected
			_ = s.repo.UpdateDecision(ctx, d)
			return nil, fmt.Errorf("scale deployment: %w", scaleErr)
		}
	}

	now := time.Now().UTC()
	d.Status = domain.DecisionApplied
	d.ExecutedAt = &now
	if err := s.repo.UpdateDecision(ctx, d); err != nil {
		return nil, fmt.Errorf("update decision: %w", err)
	}
	return d, nil
}

// RejectDecision marks a pending decision as rejected without applying it.
func (s *ScalingService) RejectDecision(ctx context.Context, id string) error {
	d, err := s.repo.GetDecision(ctx, id)
	if err != nil {
		return err
	}
	d.Status = domain.DecisionRejected
	return s.repo.UpdateDecision(ctx, d)
}
