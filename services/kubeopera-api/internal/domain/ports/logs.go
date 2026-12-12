package ports

import (
	"context"
	"time"
)

// LogEntry is one stored log line with its stream's labels.
type LogEntry struct {
	TimeNS int64
	Line   string
	Labels map[string]string
}

// LogQuery asks for at most Limit lines in [Start, End).
type LogQuery struct {
	LogQL      string
	Start, End time.Time
	Limit      int
	Oldest     bool // oldest lines first; otherwise the newest
}

// LogQuerier reads stored logs. Only kubeopera-api builds these queries, with
// the tenant's namespaces pinned; tenants never send LogQL.
type LogQuerier interface {
	QueryLogs(ctx context.Context, q LogQuery) ([]LogEntry, error)
}
