package argo

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// ArgoService is a thin adapter around the Argo Rollouts API.
// For now, it provides no-op implementations that satisfy the interface,
// ready to be extended with real Argo client integration.
type ArgoService struct{}

func NewArgoService(client interface{}) *ArgoService {
	return &ArgoService{}
}

var _ ports.ArgoRolloutsService = (*ArgoService)(nil)

func (s *ArgoService) GetCanaryStatus(ctx context.Context, namespace, name string) (*models.ActiveCanary, error) {
	return &models.ActiveCanary{Active: false}, nil
}

func (s *ArgoService) PromoteCanary(ctx context.Context, namespace, name string) error {
	return nil
}

func (s *ArgoService) AbortCanary(ctx context.Context, namespace, name string) error {
	return nil
}

func (s *ArgoService) PauseCanary(ctx context.Context, namespace, name string) error {
	return nil
}

func (s *ArgoService) ResumeCanary(ctx context.Context, namespace, name string) error {
	return nil
}

func (s *ArgoService) GetBlueGreenStatus(ctx context.Context, namespace, name string) (*models.BlueGreenStatus, error) {
	return &models.BlueGreenStatus{}, nil
}

func (s *ArgoService) SwitchBlueGreen(ctx context.Context, namespace, name string) error {
	return nil
}
