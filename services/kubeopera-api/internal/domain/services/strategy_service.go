package services

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type StrategyService struct {
	strategyRepo ports.StrategyRepository
	argoService  ports.ArgoRolloutsService
}

func NewStrategyService(
	strategyRepo ports.StrategyRepository,
	argoService ports.ArgoRolloutsService,
) *StrategyService {
	return &StrategyService{
		strategyRepo: strategyRepo,
		argoService:  argoService,
	}
}

func (s *StrategyService) GetStrategy(ctx context.Context, appID string) (*models.DeploymentStrategy, error) {
	return s.strategyRepo.FindByAppID(ctx, appID)
}

func (s *StrategyService) UpdateStrategy(ctx context.Context, appID string, strategy *models.DeploymentStrategy) error {
	// Basic validation aligned with domain model
	if strategy == nil {
		return fmt.Errorf("strategy is required")
	}
	if strategy.Type == "" {
		return fmt.Errorf("strategy type is required")
	}

	return s.strategyRepo.Update(ctx, appID, strategy)
}

func (s *StrategyService) GetCanaryStatus(ctx context.Context, namespace, name string) (*models.ActiveCanary, error) {
	if s.argoService == nil {
		return &models.ActiveCanary{Active: false}, nil
	}
	return s.argoService.GetCanaryStatus(ctx, namespace, name)
}

func (s *StrategyService) PromoteCanary(ctx context.Context, namespace, name string) error {
	if s.argoService == nil {
		return nil
	}
	return s.argoService.PromoteCanary(ctx, namespace, name)
}

func (s *StrategyService) AbortCanary(ctx context.Context, namespace, name string) error {
	if s.argoService == nil {
		return nil
	}
	return s.argoService.AbortCanary(ctx, namespace, name)
}

func (s *StrategyService) PauseCanary(ctx context.Context, namespace, name string) error {
	if s.argoService == nil {
		return nil
	}
	return s.argoService.PauseCanary(ctx, namespace, name)
}

func (s *StrategyService) ResumeCanary(ctx context.Context, namespace, name string) error {
	if s.argoService == nil {
		return nil
	}
	return s.argoService.ResumeCanary(ctx, namespace, name)
}

func (s *StrategyService) GetBlueGreenStatus(ctx context.Context, namespace, name string) (*models.BlueGreenStatus, error) {
	if s.argoService == nil {
		// Return an empty status when Argo is not configured
		return &models.BlueGreenStatus{}, nil
	}
	return s.argoService.GetBlueGreenStatus(ctx, namespace, name)
}

func (s *StrategyService) SwitchBlueGreen(ctx context.Context, namespace, name string) error {
	if s.argoService == nil {
		return nil
	}
	return s.argoService.SwitchBlueGreen(ctx, namespace, name)
}
