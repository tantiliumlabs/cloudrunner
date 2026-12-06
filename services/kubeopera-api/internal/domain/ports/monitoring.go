package ports

import (
	"context"
	"time"
)

// MetricsQuerier runs a PromQL range query that aggregates to a single series.
// Only kubeopera-api builds these queries, with the tenant's namespaces pinned;
// tenants never send PromQL.
type MetricsQuerier interface {
	// QueryRange returns the first series' values keyed by Unix seconds. Steps
	// with no value (no data, NaN or Inf) are left out.
	QueryRange(ctx context.Context, query string, start, end time.Time, step time.Duration) (map[int64]float64, error)
}
