package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// DeployEventFilter selects deploy events. TenantID follows the
// AppRepository convention: the caller's own tenant, or "" for staff and
// internal callers (unrestricted).
type DeployEventFilter struct {
	TenantID     string
	CloudSpaceID string
	AppID        string
	Since        time.Time
	// Until is an exclusive upper bound; zero means none.
	Until time.Time
	// ChangeTypes keeps only these types; empty keeps all.
	ChangeTypes []models.ChangeType
	// AppSearch matches part of the app's name, ignoring case.
	AppSearch string
	Limit     int
	Offset    int
}

type DeployEventRepository interface {
	Record(ctx context.Context, e *models.DeployEvent) error
	// List returns matching events, newest first.
	List(ctx context.Context, filter DeployEventFilter) ([]*models.DeployEvent, error)
	// Summarize counts events by type. It ignores filter.ChangeTypes, Limit
	// and Offset, so the same summary serves every tab of a filtered view.
	Summarize(ctx context.Context, filter DeployEventFilter) (models.DeploySummary, error)
	// LatestByApp returns each app's most recent event, keyed by app ID;
	// apps without any event are absent from the map.
	LatestByApp(ctx context.Context, tenantID string, appIDs []string) (map[string]*models.DeployEvent, error)
}

// DeployEventPublisher announces deploy events on the message bus
// (routing key app.deployed). Fire-and-forget: implementations queue the
// event and deliver it in the background, so a slow or unreachable broker
// can never delay or fail the change being recorded.
type DeployEventPublisher interface {
	PublishDeployed(ctx context.Context, e *models.DeployEvent)
}
