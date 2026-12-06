package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

// AppIncidentRepository stores what incidents about tenant apps need on
// top of Repository.
type AppIncidentRepository interface {
	// FindOpenAppIncident returns the app's unresolved incident, or nil.
	FindOpenAppIncident(ctx context.Context, appID string) (*domain.Incident, error)
	// ListAppIncidents returns an app's incidents, newest first. namespace
	// and status narrow it further when set.
	ListAppIncidents(ctx context.Context, appID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error)
	// SaveAppChange records a change once; false when it was already stored.
	SaveAppChange(ctx context.Context, c *domain.AppChange) (bool, error)
	// ListAppChanges returns an app's changes in [since, until], oldest first.
	ListAppChanges(ctx context.Context, appID string, since, until time.Time) ([]domain.AppChange, error)
}

// IncidentReportRepository counts a cloudspace's app incidents for a report.
type IncidentReportRepository interface {
	CountAppIncidents(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) (*domain.AppIncidentCounts, error)
}
