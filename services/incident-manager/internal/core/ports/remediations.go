package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

// RemediationRepository stores proposed incident fixes.
type RemediationRepository interface {
	// SaveRemediation inserts a proposal once per (incident, kind); false
	// when one of that kind already exists.
	SaveRemediation(ctx context.Context, rm *domain.Remediation) (bool, error)
	// UpdateRemediation saves rm only while its stored status is still
	// from; false when someone else changed it first.
	UpdateRemediation(ctx context.Context, rm *domain.Remediation, from domain.RemediationStatus) (bool, error)
	GetRemediation(ctx context.Context, id string) (*domain.Remediation, error)
	// ListRemediations returns an incident's fixes, recommended first.
	ListRemediations(ctx context.Context, incidentID string) ([]domain.Remediation, error)
	ListRemediationsByStatus(ctx context.Context, status domain.RemediationStatus) ([]domain.Remediation, error)
}

// AppRevision is one deployed version of an app.
type AppRevision struct {
	Revision    int       `json:"revision"`
	Image       string    `json:"image"`
	MemoryLimit string    `json:"-"`
	CPULimit    string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	IsCurrent   bool      `json:"is_current"`
}

// AppRevisions is an app's history, newest first, with its live size.
type AppRevisions struct {
	Revisions     []AppRevision
	MemoryLimit   string
	MemoryRequest string
	Replicas      int
}

// AppHealth is one look at a running app.
type AppHealth struct {
	Healthy bool
	Summary string
	Ready   int
	Desired int
	Images  []string // what the ready copies run
}

// Actor is who approved a change; the platform records it as theirs.
type Actor struct {
	ID    string
	Email string
}

// AppPlatform changes and inspects tenant apps (kubeopera-api's internal
// routes), always scoped to the app's tenant.
type AppPlatform interface {
	ListRevisions(ctx context.Context, tenantID, appID string) (*AppRevisions, error)
	Rollback(ctx context.Context, tenantID, appID string, revision int, actor Actor, incidentID, remediationID string) error
	// SetMemory changes the memory limit (request too, when given) and
	// returns the limit and request it replaced.
	SetMemory(ctx context.Context, tenantID, appID, limit, request string, actor Actor, incidentID, remediationID string) (prevLimit, prevRequest string, err error)
	Health(ctx context.Context, tenantID, appID string) (*AppHealth, error)
}
