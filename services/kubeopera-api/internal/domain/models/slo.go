package models

import "time"

// SLOKind is what an SLO measures.
type SLOKind string

const (
	// SLOAvailability: requests that didn't fail with a 5xx, or address
	// checks that answered.
	SLOAvailability SLOKind = "availability"
	// SLOLatency: requests answered within the threshold.
	SLOLatency SLOKind = "latency"
)

// SLOSource is where availability is measured.
type SLOSource string

const (
	// SLOSourceAuto uses requests when there were enough, else address checks.
	SLOSourceAuto     SLOSource = "auto"
	SLOSourceRequests SLOSource = "requests"
	SLOSourceUptime   SLOSource = "uptime"
)

// SLO is a tenant's objective for one app.
type SLO struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"-"`
	CloudSpaceID       string    `json:"cloud_space_id"`
	AppID              string    `json:"app_id"`
	AppName            string    `json:"app_name"`
	Kind               SLOKind   `json:"kind"`
	Target             float64   `json:"target"`
	WindowDays         int       `json:"window_days"`
	LatencyThresholdMs int       `json:"latency_threshold_ms,omitempty"`
	Source             SLOSource `json:"source"`
	NotifyEmail        string    `json:"notify_email,omitempty"`
	Enabled            bool      `json:"enabled"`
	CreatedBy          string    `json:"-"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// SLOSample is one hour of good and total events.
type SLOSample struct {
	SLOID  string
	Hour   time.Time
	Good   float64
	Total  float64
	Source SLOSource
}
