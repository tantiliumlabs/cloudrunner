package services

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/ports"
)

type ActionService struct {
	repo      ports.ActionRepository
	executor  ports.KubernetesExecutor
	publisher ports.OutcomePublisher
}

func NewActionService(repo ports.ActionRepository, executor ports.KubernetesExecutor, publisher ports.OutcomePublisher) *ActionService {
	return &ActionService{repo: repo, executor: executor, publisher: publisher}
}

// queueActionTypes maps the decision types analysis-agent publishes to the
// action types this service can run from the event queue. Its full names
// are accepted too. Anything else (drain, rollback, uncordon) only runs
// through agent-runtime's policy gate, never from the queue.
var queueActionTypes = map[string]domain.ActionType{
	"scale":                              domain.ActionScaleDeployment,
	"restart":                            domain.ActionRestartPod,
	"cordon":                             domain.ActionCordonNode,
	"notify":                             domain.ActionNotify,
	string(domain.ActionScaleDeployment): domain.ActionScaleDeployment,
	string(domain.ActionRestartPod):      domain.ActionRestartPod,
	string(domain.ActionCordonNode):      domain.ActionCordonNode,
}

// NotifyNotDelivered is the reason recorded on a notify action: there is
// no notification channel behind it yet, so it is logged and marked
// skipped rather than reported as a success the feedback loop would learn
// from.
const NotifyNotDelivered = "notification not delivered: no channel configured (logged only)"

// ProcessDecision records each decision from analysis-agent. Nothing that
// changes the cluster runs here: every write waits as pending for a person
// to approve it (the decision's auto_approve flag is kept for reference
// but ignored). A decision this service cannot run (unknown type, or no
// named target) is recorded as skipped with the reason.
func (s *ActionService) ProcessDecision(ctx context.Context, msg *domain.DecisionMessage) error {
	for _, d := range msg.Result.Decisions {
		req := NewQueuedRequest(msg, d, time.Now().UTC())
		if err := s.repo.Save(ctx, req); err != nil {
			slog.Warn("save action request", "err", err)
			continue
		}
		switch {
		case req.Status == domain.ActionStatusSkipped:
			slog.Warn("action skipped", "id", req.ID, "type", d.Type, "reason", req.Error)
			s.publishOutcome(ctx, req)
		case req.ActionType == domain.ActionNotify:
			s.notify(ctx, req)
		default:
			slog.Info("action queued for human approval", "id", req.ID, "type", req.ActionType)
		}
	}
	return nil
}

// NewQueuedRequest turns one decision into an action request: pending for
// a write, or skipped with the reason when it cannot be run.
func NewQueuedRequest(msg *domain.DecisionMessage, d domain.Decision, now time.Time) *domain.ActionRequest {
	req := &domain.ActionRequest{
		ID:          uuid.New().String(),
		ClusterID:   msg.ClusterID,
		ResultID:    msg.ResultID,
		DecisionID:  d.ID,
		ActionType:  domain.ActionType(d.Type),
		TargetKind:  d.Target.Kind,
		TargetName:  d.Target.Name,
		Namespace:   d.Target.Namespace,
		Reason:      d.Reason,
		Confidence:  d.Confidence,
		AutoApprove: d.AutoApprove,
		Status:      domain.ActionStatusPending,
		CreatedAt:   now,
	}
	t, ok := queueActionTypes[d.Type]
	if !ok {
		return skip(req, now, fmt.Sprintf("action type %q cannot run from the event queue", d.Type))
	}
	req.ActionType = t
	if t != domain.ActionNotify && req.TargetName == "" {
		return skip(req, now, "decision names no target")
	}
	if (t == domain.ActionScaleDeployment || t == domain.ActionRestartPod) && req.Namespace == "" {
		return skip(req, now, "decision names no namespace")
	}
	return req
}

func skip(req *domain.ActionRequest, now time.Time, reason string) *domain.ActionRequest {
	req.Status = domain.ActionStatusSkipped
	req.Error = reason
	req.CompletedAt = &now
	return req
}

// notify logs the notice and records it as skipped: nothing is delivered.
func (s *ActionService) notify(ctx context.Context, req *domain.ActionRequest) {
	slog.Info("notify action (not delivered)", "id", req.ID, "reason", req.Reason, "cluster", req.ClusterID)
	now := time.Now().UTC()
	req.ExecutedAt = &now
	skip(req, now, NotifyNotDelivered)
	_ = s.repo.Update(ctx, req)
	s.publishOutcome(ctx, req)
}

func (s *ActionService) ApproveAction(ctx context.Context, id string) error {
	req, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if req == nil {
		return fmt.Errorf("action %s not found", id)
	}
	if req.Status != domain.ActionStatusPending {
		return fmt.Errorf("action %s is not pending (status: %s)", id, req.Status)
	}
	go s.execute(context.Background(), req)
	return nil
}

func (s *ActionService) RejectAction(ctx context.Context, id string) error {
	req, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if req == nil {
		return fmt.Errorf("action %s not found", id)
	}
	req.Status = domain.ActionStatusSkipped
	return s.repo.Update(ctx, req)
}

func (s *ActionService) ListPending(ctx context.Context, clusterID string) ([]*domain.ActionRequest, error) {
	all, err := s.repo.List(ctx, clusterID, 200)
	if err != nil {
		return nil, err
	}
	pending := make([]*domain.ActionRequest, 0)
	for _, a := range all {
		if a.Status == domain.ActionStatusPending {
			pending = append(pending, a)
		}
	}
	return pending, nil
}

func (s *ActionService) execute(ctx context.Context, req *domain.ActionRequest) {
	now := time.Now().UTC()
	req.Status = domain.ActionStatusExecuting
	req.ExecutedAt = &now
	_ = s.repo.Update(ctx, req)

	var execErr error
	switch req.ActionType {
	case domain.ActionScaleDeployment:
		execErr = s.executor.ScaleDeployment(ctx, req.Namespace, req.TargetName, 0) // 0 = +1 replica logic in executor
	case domain.ActionRestartPod:
		execErr = s.executor.RestartPod(ctx, req.Namespace, req.TargetName)
	case domain.ActionCordonNode:
		execErr = s.executor.CordonNode(ctx, req.TargetName)
	default:
		// notify never reaches here (see notify), and anything else was
		// skipped at intake; refuse rather than report a no-op as success.
		execErr = fmt.Errorf("action type %q cannot be executed", req.ActionType)
	}

	completed := time.Now().UTC()
	req.CompletedAt = &completed
	if execErr != nil {
		req.Status = domain.ActionStatusFailed
		req.Error = execErr.Error()
		slog.Warn("action execution failed", "id", req.ID, "type", req.ActionType, "err", execErr)
	} else {
		req.Status = domain.ActionStatusSuccess
	}
	_ = s.repo.Update(ctx, req)

	s.publishOutcome(ctx, req)
}

func (s *ActionService) publishOutcome(ctx context.Context, req *domain.ActionRequest) {
	if s.publisher == nil {
		return
	}
	executedAt := req.CreatedAt
	if req.ExecutedAt != nil {
		executedAt = *req.ExecutedAt
	}
	outcome := &domain.ActionOutcome{
		RequestID:  req.ID,
		ClusterID:  req.ClusterID,
		DecisionID: req.DecisionID,
		ActionType: req.ActionType,
		TargetKind: req.TargetKind,
		TargetName: req.TargetName,
		Namespace:  req.Namespace,
		Status:     req.Status,
		Error:      req.Error,
		ExecutedAt: executedAt,
	}
	if err := s.publisher.Publish(ctx, outcome); err != nil {
		slog.Warn("publish outcome", "err", err)
	}
}

func (s *ActionService) ListActions(ctx context.Context, clusterID string, limit int) ([]*domain.ActionRequest, error) {
	return s.repo.List(ctx, clusterID, limit)
}

func (s *ActionService) GetAction(ctx context.Context, id string) (*domain.ActionRequest, error) {
	return s.repo.Get(ctx, id)
}
