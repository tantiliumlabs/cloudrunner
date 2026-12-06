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

func (s *ActionService) ProcessDecision(ctx context.Context, msg *domain.DecisionMessage) error {
	for _, d := range msg.Result.Decisions {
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
			CreatedAt:   time.Now().UTC(),
		}
		if err := s.repo.Save(ctx, req); err != nil {
			slog.Warn("save action request", "err", err)
		}
		if d.AutoApprove {
			go s.execute(context.Background(), req)
		} else {
			slog.Info("action queued for human approval", "id", req.ID, "type", d.Type)
		}
	}
	return nil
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
		if a.Status == domain.ActionStatusPending && !a.AutoApprove {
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
	case domain.ActionNotify:
		slog.Info("notify action", "reason", req.Reason, "cluster", req.ClusterID)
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

	if s.publisher != nil {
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
			ExecutedAt: *req.ExecutedAt,
		}
		if err := s.publisher.Publish(ctx, outcome); err != nil {
			slog.Warn("publish outcome", "err", err)
		}
	}
}

func (s *ActionService) ListActions(ctx context.Context, clusterID string, limit int) ([]*domain.ActionRequest, error) {
	return s.repo.List(ctx, clusterID, limit)
}

func (s *ActionService) GetAction(ctx context.Context, id string) (*domain.ActionRequest, error) {
	return s.repo.Get(ctx, id)
}
