package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type SLOType string

const (
	SLOTypeAvailability SLOType = "availability"
	SLOTypeLatency      SLOType = "latency"
	SLOTypeErrorRate    SLOType = "error_rate"
	SLOTypeThroughput   SLOType = "throughput"
)

// WindowPlaceholder in GoodQuery and TotalQuery is replaced with the range
// being measured: the SLO window for its SLI, 5m..6h for burn rates.
const WindowPlaceholder = "$__window"

// SLO is one of the platform's own objectives. Platform staff only: the
// queries are PromQL run as written.
type SLO struct {
	bun.BaseModel `bun:"table:slos.slos,alias:s"`

	ID        string  `bun:"id,pk"          json:"id"`
	Name      string  `bun:"name"           json:"name"`
	Service   string  `bun:"service"        json:"service"`
	Namespace string  `bun:"namespace"      json:"namespace"`
	Type      SLOType `bun:"type"           json:"type"`
	Target    float64 `bun:"target"         json:"target"` // e.g. 0.999 = 99.9%
	// GoodQuery and TotalQuery count good and all events over $__window.
	GoodQuery  string `bun:"good_query"     json:"good_query"`
	TotalQuery string `bun:"total_query"    json:"total_query"`
	// PromQuery is the older form: one query returning the SLI (0..1). It
	// has no burn rates over short windows.
	PromQuery   string    `bun:"prom_query"     json:"prom_query"`
	WindowDays  int       `bun:"window_days"    json:"window_days"`
	Description string    `bun:"description"    json:"description"`
	Enabled     bool      `bun:"enabled"        json:"enabled"`
	CreatedAt   time.Time `bun:"created_at"     json:"created_at"`
	UpdatedAt   time.Time `bun:"updated_at"     json:"updated_at"`
}

// UsesCounters reports whether the SLO has a good/total pair.
func (s *SLO) UsesCounters() bool { return s.GoodQuery != "" && s.TotalQuery != "" }

// SLO statuses.
const (
	StatusHealthy   = "healthy"
	StatusAtRisk    = "at_risk"
	StatusBreaching = "breaching"
	StatusNoData    = "no_data"
)

type SLOStatus struct {
	SLOID   string  `json:"slo_id"`
	Name    string  `json:"name"`
	Service string  `json:"service"`
	Type    SLOType `json:"type"`
	Target  float64 `json:"target"`
	// CurrentSLI is over the SLO window; 0 with NoData.
	CurrentSLI float64 `json:"current_sli"`
	// ErrorBudget is the share of budget left, below 0 once overspent.
	ErrorBudget float64 `json:"error_budget"`
	// BurnRate is over the whole window (1 = on course to spend it all).
	BurnRate    float64   `json:"burn_rate"`
	Burn1h      *float64  `json:"burn_1h"`
	Burn6h      *float64  `json:"burn_6h"`
	Breaching   bool      `json:"breaching"`
	Status      string    `json:"status"`
	NoData      bool      `json:"no_data"`
	Error       string    `json:"error,omitempty"`
	WindowDays  int       `json:"window_days"`
	EvaluatedAt time.Time `json:"evaluated_at"`
}

type SLOSummary struct {
	Total     int         `json:"total"`
	Breaching int         `json:"breaching"`
	AtRisk    int         `json:"at_risk"`
	Healthy   int         `json:"healthy"`
	NoData    int         `json:"no_data"`
	SLOs      []SLOStatus `json:"slos"`
}

// Evaluation is one hourly record of an SLO.
type Evaluation struct {
	bun.BaseModel `bun:"table:slos.slo_evaluations,alias:e"`

	SLOID           string    `bun:"slo_id,pk"        json:"slo_id"`
	Hour            time.Time `bun:"hour,pk"          json:"hour"`
	SLI             *float64  `bun:"sli"              json:"sli"`
	BudgetRemaining *float64  `bun:"budget_remaining" json:"budget_remaining"`
	Burn1h          *float64  `bun:"burn_1h"          json:"burn_1h"`
	Burn6h          *float64  `bun:"burn_6h"          json:"burn_6h"`
}
