package services

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// IncidentService manages the incident lifecycle.
type IncidentService struct {
	repo     ports.Repository
	notifier ports.Notifier
}

func NewIncidentService(repo ports.Repository, notifier ports.Notifier) *IncidentService {
	return &IncidentService{repo: repo, notifier: notifier}
}

// Create persists a new incident and records the created event.
func (s *IncidentService) Create(ctx context.Context, inc *domain.Incident) error {
	if inc.ID == "" {
		inc.ID = uuid.New().String()
	}
	if inc.Status == "" {
		inc.Status = domain.StatusOpen
	}
	if inc.CreatedAt.IsZero() {
		inc.CreatedAt = time.Now().UTC()
	}
	if inc.SourceEventIDs == nil {
		// The column is NOT NULL with no default; a nil slice marshals to
		// SQL NULL via the bun array tag, not '{}'. Callers that don't
		// track discrete source event IDs (e.g. anomaly/posture-derived
		// incidents) never set this, so every such insert failed until
		// normalized here.
		inc.SourceEventIDs = []string{}
	}
	if inc.SummaryEvidence == nil {
		inc.SummaryEvidence = []domain.Evidence{} // '[]', not JSON null
	}
	if err := s.repo.SaveIncident(ctx, inc); err != nil {
		return fmt.Errorf("save incident: %w", err)
	}
	_ = s.appendEvent(ctx, inc.ID, "created", fmt.Sprintf("Incident created: %s", inc.Title), "system")
	if s.notifier != nil {
		_ = s.notifier.Notify(ctx, inc, fmt.Sprintf("[%s] New %s incident: %s", inc.Severity, inc.Category, inc.Title))
	}
	return nil
}

// Get returns an incident by ID.
func (s *IncidentService) Get(ctx context.Context, id string) (*domain.Incident, error) {
	return s.repo.GetIncident(ctx, id)
}

// List returns incidents filtered by cluster, namespace, and status.
func (s *IncidentService) List(ctx context.Context, clusterID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.repo.ListIncidents(ctx, clusterID, namespace, status, limit)
}

// Acknowledge marks the incident as being investigated.
func (s *IncidentService) Acknowledge(ctx context.Context, id, by string) error {
	inc, err := s.repo.GetIncident(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	inc.Status = domain.StatusInvestigating
	inc.AcknowledgedAt = &now
	if by != "" {
		inc.AssignedTo = by
	}
	if err := s.repo.UpdateIncident(ctx, inc); err != nil {
		return err
	}
	return s.appendEvent(ctx, id, "acknowledged", fmt.Sprintf("Acknowledged by %s", by), by)
}

// Resolve marks the incident resolved and calculates MTTR.
func (s *IncidentService) Resolve(ctx context.Context, id, by string) error {
	inc, err := s.repo.GetIncident(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	inc.Status = domain.StatusResolved
	inc.ResolvedAt = &now
	inc.MTTRSecs = int64(now.Sub(inc.CreatedAt).Seconds())
	if err := s.repo.UpdateIncident(ctx, inc); err != nil {
		return err
	}
	msg := fmt.Sprintf("Incident resolved by %s (MTTR: %ds)", by, inc.MTTRSecs)
	return s.appendEvent(ctx, id, "resolved", msg, by)
}

// Timeline returns the ordered event history for an incident.
func (s *IncidentService) Timeline(ctx context.Context, incidentID string) ([]domain.IncidentEvent, error) {
	return s.repo.ListEvents(ctx, incidentID)
}

// Metrics returns aggregate SRE metrics.
func (s *IncidentService) Metrics(ctx context.Context, clusterID, namespace string) (*domain.IncidentMetrics, error) {
	return s.repo.GetMetrics(ctx, clusterID, namespace)
}

func (s *IncidentService) appendEvent(ctx context.Context, incidentID, eventType, message, author string) error {
	return s.repo.AppendEvent(ctx, &domain.IncidentEvent{
		ID:         uuid.New().String(),
		IncidentID: incidentID,
		EventType:  eventType,
		Message:    message,
		Author:     author,
		OccurredAt: time.Now().UTC(),
	})
}
