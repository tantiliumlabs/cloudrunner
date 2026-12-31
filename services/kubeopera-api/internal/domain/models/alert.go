package models

import "time"

// AlertKind is what an alert rule watches.
type AlertKind string

const (
	AlertAppDown    AlertKind = "app_down"
	AlertErrorRate  AlertKind = "error_rate"  // % of requests answered 5xx
	AlertLatencyP95 AlertKind = "latency_p95" // milliseconds
	AlertCPU        AlertKind = "cpu"         // % of the CPU limit
	AlertMemory     AlertKind = "memory"      // % of the memory limit
	AlertRestarts   AlertKind = "restarts"    // container restarts in the window
	// AlertMemoryForecast fires before memory runs out: its threshold is how
	// many minutes ahead to warn.
	AlertMemoryForecast AlertKind = "memory_forecast"
)

const (
	AlertWarning = "warning"
	// AlertCritical also opens an incident.
	AlertCritical = "critical"
)

// AlertRule is when a tenant wants to be told about an app.
type AlertRule struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"-"`
	CloudSpaceID  string    `json:"cloud_space_id"`
	AppID         string    `json:"app_id"` // empty: every app in the cloudspace
	AppName       string    `json:"app_name,omitempty"`
	Kind          AlertKind `json:"kind"`
	Threshold     float64   `json:"threshold"`
	WindowMinutes int       `json:"window_minutes"`
	Severity      string    `json:"severity"`
	Enabled       bool      `json:"enabled"`
	CreatedBy     string    `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// AlertChannelKind is how a channel delivers.
type AlertChannelKind string

const (
	AlertChannelEmail   AlertChannelKind = "email"
	AlertChannelSlack   AlertChannelKind = "slack"
	AlertChannelWebhook AlertChannelKind = "webhook"
)

// AlertChannel is where a cloudspace's alerts go.
type AlertChannel struct {
	ID           string           `json:"id"`
	TenantID     string           `json:"-"`
	CloudSpaceID string           `json:"cloud_space_id"`
	Kind         AlertChannelKind `json:"kind"`
	Name         string           `json:"name"`
	// Target is safe to show: an email address, or a URL without its path.
	Target string `json:"target"`
	// Sealed is the encrypted AlertChannelSecret; nil for email.
	Sealed       []byte     `json:"-"`
	CriticalOnly bool       `json:"critical_only"`
	Enabled      bool       `json:"enabled"`
	LastSentAt   *time.Time `json:"last_sent_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	CreatedBy    string     `json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
}

// AlertChannelSecret is what a Slack or webhook channel must keep private.
type AlertChannelSecret struct {
	URL        string `json:"url"`
	SigningKey string `json:"signing_key,omitempty"`
}

// AlertEvent is one time a rule fired for an app.
type AlertEvent struct {
	ID            string    `json:"id"`
	RuleID        string    `json:"rule_id"`
	TenantID      string    `json:"-"`
	CloudSpaceID  string    `json:"cloud_space_id"`
	AppID         string    `json:"app_id"`
	AppName       string    `json:"app_name"`
	Kind          AlertKind `json:"kind"`
	Severity      string    `json:"severity"`
	Threshold     float64   `json:"threshold"`
	Value         float64   `json:"value"` // when it fired
	WindowMinutes int       `json:"window_minutes"`
	Summary       string    `json:"summary"`
	StartedAt     time.Time `json:"started_at"`
	// OKSince is when an open alert was last seen back to normal.
	OKSince    *time.Time `json:"-"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

const (
	AlertFiring   = "firing"
	AlertResolved = "resolved"
)

// AlertDelivery is one message owed to one channel.
type AlertDelivery struct {
	Type      string // AlertFiring or AlertResolved
	Attempts  int    // including this one
	CreatedAt time.Time
	Event     AlertEvent
	Channel   AlertChannel
}
