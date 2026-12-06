package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

var (
	ErrSLONotFound = errors.New("SLO not found")
	ErrSLOExists   = errors.New("this app already has an SLO of that kind")
)

// SLORepository stores tenant SLOs, their hourly samples and sent alerts.
type SLORepository interface {
	CreateSLO(ctx context.Context, slo *models.SLO) error
	UpdateSLO(ctx context.Context, slo *models.SLO) error
	DeleteSLO(ctx context.Context, tenantID, id string) error
	GetSLO(ctx context.Context, tenantID, id string) (*models.SLO, error)
	ListSLOs(ctx context.Context, tenantID, cloudSpaceID string) ([]models.SLO, error)
	// ListEnabledSLOs is every enabled SLO on the platform, for the sampler.
	ListEnabledSLOs(ctx context.Context) ([]models.SLO, error)

	RecordSLOSamples(ctx context.Context, samples []models.SLOSample) error
	// SLOSamples returns the samples for hours in [from, to), oldest first.
	SLOSamples(ctx context.Context, sloIDs []string, from, to time.Time) ([]models.SLOSample, error)
	// SampledHours lists the hours in [from, to) that already have a sample.
	SampledHours(ctx context.Context, sloID string, from, to time.Time) (map[int64]bool, error)
	PruneSLOSamples(ctx context.Context, before time.Time) error

	// MarkDefaultsApplied records that an app got its default SLOs and
	// reports whether this call was the first.
	MarkDefaultsApplied(ctx context.Context, appID string) (bool, error)
	// MarkSLOAlert records a burn alert and reports whether it's new.
	MarkSLOAlert(ctx context.Context, sloID, severity string, periodStart time.Time) (bool, error)
	UnmarkSLOAlert(ctx context.Context, sloID, severity string, periodStart time.Time) error
}

// UptimeCounter counts one app's address checks in [from, to).
type UptimeCounter interface {
	UptimeCounts(ctx context.Context, appID string, from, to time.Time) (checks, up int, err error)
}

// VectorSample is one series of an instant query.
type VectorSample struct {
	Labels map[string]string
	Value  float64
}

// RangeSeries is one series of a range query, values keyed by Unix seconds.
type RangeSeries struct {
	Labels map[string]string
	Values map[int64]float64
}

// MetricsSeriesQuerier runs PromQL built by kubeopera-api, with the tenant's
// namespaces pinned, and returns every series rather than the first.
type MetricsSeriesQuerier interface {
	QueryVector(ctx context.Context, query string, at time.Time) ([]VectorSample, error)
	QueryRangeSeries(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]RangeSeries, error)
}
