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
// in a failed state -- only failed hand-offs can be retried.
var ErrRemediationNotRetryable = errors.New("remediation is not in a failed state")

// ErrAgentRuntimeUnavailable is returned by Retry when this instance has no
// agent-runtime configured.
var ErrAgentRuntimeUnavailable = errors.New("agent-runtime is not configured on this instance")

// HealingService hands anomalies to agent-runtime (AG-9). It no longer acts
// on the cluster: agent-runtime starts an automatic run, scoped to the
// tenant that owns the namespace, and any change it proposes waits for a
// person to approve it. Each hand-off is recorded as a RemediationLog.
type HealingService struct {
	repo      ports.AnomalyRepository
	runs      ports.AgentRuns
	publisher ports.EventPublisher
}

// NewHealingService: runs may be nil (no agent-runtime); anomalies are then
// recorded with a skipped hand-off.
func NewHealingService(repo ports.AnomalyRepository, runs ports.AgentRuns, publisher ports.EventPublisher) *HealingService {
	return &HealingService{repo: repo, runs: runs, publisher: publisher}
}

// Decide maps an anomaly event to the detector's suggested remedy, passed to
// agent-runtime as a hint.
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

// Remediate hands the event to agent-runtime and records the outcome. A
// failed hand-off is recorded (and can be retried), not returned, so the
// broker doesn't redeliver the anomaly.
func (s *HealingService) Remediate(ctx context.Context, event *domain.AnomalyEvent) error {
	action := s.Decide(event)
	rlog := &domain.RemediationLog{
		ID:         uuid.New().String(),
		AnomalyID:  event.ID,
		ClusterID:  event.ClusterID,
		ActionType: action,
		TargetKind: targetKind(action),
		TargetName: event.Resource,
		Namespace:  event.Namespace,
		Status:     domain.RemediationPending,
		ExecutedAt: time.Now().UTC(),
	}
	if err := s.repo.SaveRemediation(ctx, rlog); err != nil {
		return fmt.Errorf("save remediation: %w", err)
	}
	s.handOff(ctx, event, rlog)
	return nil
}

// Retry hands a failed hand-off's anomaly over again, as a new log, so the
// failure stays in the history.
func (s *HealingService) Retry(ctx context.Context, id string) (*domain.RemediationLog, error) {
	original, err := s.repo.GetRemediation(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrRemediationNotFound, id, err)
	}
	if original.Status != domain.RemediationFailed {
		return nil, fmt.Errorf("%w: remediation %s is %s", ErrRemediationNotRetryable, id, original.Status)
	}
	if s.runs == nil {
		return nil, ErrAgentRuntimeUnavailable
	}
	event, err := s.repo.GetEvent(ctx, original.AnomalyID)
	if err != nil || event == nil {
		return nil, fmt.Errorf("%w: anomaly %s of remediation %s", ErrRemediationNotFound, original.AnomalyID, id)
	}
	rlog := &domain.RemediationLog{
		ID:         uuid.New().String(),
		AnomalyID:  original.AnomalyID,
		ClusterID:  original.ClusterID,
		ActionType: original.ActionType,
		TargetKind: original.TargetKind,
		TargetName: original.TargetName,
		Namespace:  original.Namespace,
		Status:     domain.RemediationPending,
		ExecutedAt: time.Now().UTC(),
		Note:       "retry of " + id,
	}
	if err := s.repo.SaveRemediation(ctx, rlog); err != nil {
		return nil, fmt.Errorf("save retry remediation: %w", err)
	}
	s.handOff(ctx, event, rlog)
	return rlog, nil
}

func (s *HealingService) handOff(ctx context.Context, event *domain.AnomalyEvent, rlog *domain.RemediationLog) {
	switch {
	case s.runs == nil:
		rlog.Status, rlog.Note = domain.RemediationSkipped, "agent-runtime is not configured"
	default:
		res, err := s.runs.Investigate(ctx, event, rlog.ActionType)
		switch {
		case err != nil:
			rlog.Status, rlog.ErrorMsg = domain.RemediationFailed, err.Error()
		case res.Status == "started":
			rlog.Status, rlog.RunID, rlog.TenantID = domain.RemediationHandedOff, res.RunID, res.TenantID
		default:
			rlog.Status, rlog.TenantID = domain.RemediationSkipped, res.TenantID
			rlog.Note = res.Status
			if res.Reason != "" {
				rlog.Note += ": " + res.Reason
			}
		}
	}
	done := time.Now().UTC()
	rlog.CompletedAt = &done
	log.Printf("[handoff] anomaly=%s status=%s run=%s note=%q err=%q", event.ID, rlog.Status, rlog.RunID, rlog.Note, rlog.ErrorMsg)
	persist := context.WithoutCancel(ctx)
	_ = s.repo.UpdateRemediation(persist, rlog)
	if s.publisher != nil {
		_ = s.publisher.PublishRemediation(persist, rlog)
	}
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
