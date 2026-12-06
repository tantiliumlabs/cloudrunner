package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type SupportFilter struct {
	TenantID string
	Status   string
	Category string
	Priority string
	Limit    int
	Offset   int
}

type SupportRepository interface {
	Create(ctx context.Context, ticket *models.SupportTicket) error
	FindAll(ctx context.Context, filter SupportFilter) ([]*models.SupportTicket, int, error)
	FindByID(ctx context.Context, id string) (*models.SupportTicket, error)
	UpdateStatus(ctx context.Context, id, status, assignedTo string) error
	GetMetrics(ctx context.Context) (*models.SupportMetrics, error)
}
