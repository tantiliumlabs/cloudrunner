package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// UptimeRepository stores address checks.
type UptimeRepository interface {
	RecordUptime(ctx context.Context, samples []models.UptimeSample) error
	UptimeByAppDay(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) ([]models.UptimeTotal, error)
	// HasBeenUp reports whether the app has ever answered a check.
	HasBeenUp(ctx context.Context, appID string) (bool, error)
	// PruneUptime deletes checks older than before.
	PruneUptime(ctx context.Context, before time.Time) error
}

// DeployCounter counts the deploys a cloudspace had.
type DeployCounter interface {
	CountDeploys(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) (int, error)
}

// IncidentCounts is what happened to a cloudspace's incidents in a period.
type IncidentCounts struct {
	Total                 int     `json:"total"`
	Open                  int     `json:"open"`
	Fixed                 int     `json:"fixed"`
	Manual                int     `json:"manual"`
	MeanResolutionMinutes float64 `json:"mean_resolution_minutes"`
}

// IncidentReporter asks incident-manager for counts, as the signed-in caller
// so it applies its own tenant checks.
type IncidentReporter interface {
	Counts(ctx context.Context, authorization, cloudSpaceID string, from, to time.Time) (*IncidentCounts, error)
}
