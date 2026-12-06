package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

// Repository is the storage port for incident data.
type Repository interface {
	SaveIncident(ctx context.Context, inc *domain.Incident) error
	GetIncident(ctx context.Context, id string) (*domain.Incident, error)
	ListIncidents(ctx context.Context, clusterID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error)
	UpdateIncident(ctx context.Context, inc *domain.Incident) error
	GetMetrics(ctx context.Context, clusterID, namespace string) (*domain.IncidentMetrics, error)

	AppendEvent(ctx context.Context, ev *domain.IncidentEvent) error
	ListEvents(ctx context.Context, incidentID string) ([]domain.IncidentEvent, error)

	SaveRunbook(ctx context.Context, rb *domain.Runbook) error
	GetRunbook(ctx context.Context, id string) (*domain.Runbook, error)
	ListRunbooks(ctx context.Context, clusterID string) ([]domain.Runbook, error)
	UpdateRunbook(ctx context.Context, rb *domain.Runbook) error
	DeleteRunbook(ctx context.Context, id string) error

	SaveExecution(ctx context.Context, exec *domain.RunbookExecution) error
	UpdateExecution(ctx context.Context, exec *domain.RunbookExecution) error
	GetExecution(ctx context.Context, id string) (*domain.RunbookExecution, error)
	ListExecutions(ctx context.Context, incidentID string) ([]domain.RunbookExecution, error)

	SavePIR(ctx context.Context, pir *domain.PostIncidentReport) error
	GetPIR(ctx context.Context, incidentID string) (*domain.PostIncidentReport, error)
}
