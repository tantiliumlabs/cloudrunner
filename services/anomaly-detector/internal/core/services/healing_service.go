package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
)

// ErrRemediationNotFound is returned by Retry when the id doesn't match any
// remediation log.
var ErrRemediationNotFound = errors.New("remediation not found")

// ErrRemediationNotRetryable is returned by Retry when the remediation is not
// in a failed state -- only failed remediations can be retried.
var ErrRemediationNotRetryable = errors.New("remediation is not in a failed state")

// ErrHealerUnavailable is returned by Retry when this instance has no
// Kubernetes healer configured (e.g. started without a reachable cluster).
// Calling s.healer.Execute on a nil interface would panic the whole process
// from inside an unrecovered goroutine, so this is checked explicitly rather
// than left to fail at the call site.
var ErrHealerUnavailable = errors.New("no Kubernetes healer configured on this instance")

// HealingService decides and executes self-healing actions for anomaly events.
type HealingService struct {
	repo      ports.AnomalyRepository
	healer    ports.Healer
	publisher ports.EventPublisher
}

func NewHealingService(repo ports.AnomalyRepository, healer ports.Healer, publisher ports.EventPublisher) *HealingService {
	return &HealingService{repo: repo, healer: healer, publisher: publisher}
}

// Decide maps an anomaly event to the appropriate healing action type.
// Conservative by default — only three safe automated actions.
func (s *HealingService) Decide(event *domain.AnomalyEvent) domain.ActionType {
	switch {
	case event.Metric == "crash_loop_count" && (event.Severity == domain.SeverityHigh || event.Severity == domain.SeverityCritical):
		return domain.ActionRestartPod
	case event.Metric == "memory_usage_pct" && event.Severity == domain.SeverityCritical:
		return domain.ActionCordonNode
	case event.Metric == "cpu_usage_pct" && event.Severity == domain.SeverityHigh:
		return domain.ActionScaleDeployment
	default:
		return domain.ActionNotify
	}
}

// Remediate creates a RemediationLog and executes the decided action.
func (s *HealingService) Remediate(ctx context.Context, event *domain.AnomalyEvent, autoExecute bool) error {
	action := s.Decide(event)

	healingID := uuid.New().String()
	now := time.Now().UTC()

	rlog := &domain.RemediationLog{
		ID:         healingID,
		AnomalyID:  event.ID,
		ClusterID:  event.ClusterID,
		ActionType: action,
		TargetKind: targetKind(action),
		TargetName: event.Resource,
		Namespace:  event.Namespace,
		Status:     domain.RemediationPending,
		ExecutedAt: now,
	}

	if err := s.repo.SaveRemediation(ctx, rlog); err != nil {
		return fmt.Errorf("save remediation: %w", err)
	}

	// Notify-only actions don't need K8s calls.
	if action == domain.ActionNotify || !autoExecute {
		rlog.Status = domain.RemediationSuccess
		completed := time.Now().UTC()
		rlog.CompletedAt = &completed
		_ = s.repo.UpdateRemediation(ctx, rlog)
		if s.publisher != nil {
			_ = s.publisher.PublishRemediation(ctx, rlog)
		}
		return nil
	}

	// Execute healing action asynchronously so we don't block the consumer.
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		rlog.Status = domain.RemediationExecuting
		_ = s.repo.UpdateRemediation(bgCtx, rlog)

		ha := ports.HealingAction{
			Type:       action,
			ClusterID:  event.ClusterID,
			Namespace:  event.Namespace,
			TargetKind: rlog.TargetKind,
			TargetName: event.Resource,
		}

		err := s.healer.Execute(bgCtx, ha)
		completed := time.Now().UTC()
		rlog.CompletedAt = &completed
		if err != nil {
			rlog.Status = domain.RemediationFailed
			rlog.ErrorMsg = err.Error()
			log.Printf("[healing] action=%s target=%s/%s error=%v", action, event.Namespace, event.Resource, err)
		} else {
			rlog.Status = domain.RemediationSuccess
			log.Printf("[healing] action=%s target=%s/%s success", action, event.Namespace, event.Resource)
		}
		_ = s.repo.UpdateRemediation(bgCtx, rlog)
		if s.publisher != nil {
			_ = s.publisher.PublishRemediation(bgCtx, rlog)
		}
	}()

	return nil
}

// Retry re-executes a previously failed remediation as a new attempt. It
// creates a fresh RemediationLog rather than mutating the original, so the
// original failure stays in the audit history instead of being overwritten.
func (s *HealingService) Retry(ctx context.Context, id string) (*domain.RemediationLog, error) {
	original, err := s.repo.GetRemediation(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrRemediationNotFound, id, err)
	}
	if original.Status != domain.RemediationFailed {
		return nil, fmt.Errorf("%w: remediation %s is %s", ErrRemediationNotRetryable, id, original.Status)
	}
	if s.healer == nil {
		return nil, ErrHealerUnavailable
	}

	now := time.Now().UTC()
	rlog := &domain.RemediationLog{
		ID:         uuid.New().String(),
		AnomalyID:  original.AnomalyID,
		ClusterID:  original.ClusterID,
		ActionType: original.ActionType,
		TargetKind: original.TargetKind,
		TargetName: original.TargetName,
		Namespace:  original.Namespace,
		Status:     domain.RemediationExecuting,
		ExecutedAt: now,
	}
	if err := s.repo.SaveRemediation(ctx, rlog); err != nil {
		return nil, fmt.Errorf("save retry remediation: %w", err)
	}

	// Snapshot to return to the caller: the goroutine below mutates rlog's
	// fields concurrently, so the caller must not read that same pointer.
	result := *rlog

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		ha := ports.HealingAction{
			Type:       rlog.ActionType,
			ClusterID:  rlog.ClusterID,
			Namespace:  rlog.Namespace,
			TargetKind: rlog.TargetKind,
			TargetName: rlog.TargetName,
		}

		err := s.healer.Execute(bgCtx, ha)
		completed := time.Now().UTC()
		rlog.CompletedAt = &completed
		if err != nil {
			rlog.Status = domain.RemediationFailed
			rlog.ErrorMsg = err.Error()
			log.Printf("[healing] retry of=%s action=%s target=%s/%s error=%v", id, rlog.ActionType, rlog.Namespace, rlog.TargetName, err)
		} else {
			rlog.Status = domain.RemediationSuccess
			log.Printf("[healing] retry of=%s action=%s target=%s/%s success", id, rlog.ActionType, rlog.Namespace, rlog.TargetName)
		}
		_ = s.repo.UpdateRemediation(bgCtx, rlog)
		if s.publisher != nil {
			_ = s.publisher.PublishRemediation(bgCtx, rlog)
		}
	}()

	return &result, nil
}

func targetKind(action domain.ActionType) string {
	switch action {
	case domain.ActionRestartPod:
		return "Pod"
	case domain.ActionCordonNode:
		return "Node"
	case domain.ActionScaleDeployment:
		return "Deployment"
	default:
		return "Cluster"
	}
}
