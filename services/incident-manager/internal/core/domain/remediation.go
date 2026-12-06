package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type RemediationKind string

const (
	RemediationRollback    RemediationKind = "rollback"
	RemediationRaiseMemory RemediationKind = "raise_memory"
)

type RemediationStatus string

const (
	RemediationProposed  RemediationStatus = "proposed"
	RemediationApplying  RemediationStatus = "applying"
	RemediationVerifying RemediationStatus = "verifying"
	RemediationSucceeded RemediationStatus = "succeeded"
	RemediationFailed    RemediationStatus = "failed"
	RemediationRejected  RemediationStatus = "rejected"
	RemediationUndone    RemediationStatus = "undone"
)

// Remediation is a fix proposed for an app incident. Nothing is changed
// until someone approves it; after that it is verified, and can be undone.
type Remediation struct {
	bun.BaseModel `bun:"table:incidents.remediations,alias:rm"`

	ID         string            `bun:"id,pk"       json:"id"`
	IncidentID string            `bun:"incident_id" json:"incident_id"`
	AppID      string            `bun:"app_id"      json:"app_id"`
	TenantID   string            `bun:"tenant_id"   json:"-"`
	Kind       RemediationKind   `bun:"kind"        json:"kind"`
	Rank       int               `bun:"rank"        json:"rank"` // 0 = recommended
	Status     RemediationStatus `bun:"status"      json:"status"`
	Title      string            `bun:"title"       json:"title"`
	Rationale  string            `bun:"rationale"   json:"rationale"`

	// Rollback: the revision to go back to, and the one it replaced (Undo).
	TargetRevision int    `bun:"target_revision" json:"target_revision,omitempty"`
	TargetImage    string `bun:"target_image"    json:"target_image,omitempty"`
	FromRevision   int    `bun:"from_revision"   json:"from_revision,omitempty"`
	FromImage      string `bun:"from_image"      json:"from_image,omitempty"`
	// Raise memory: the new limit, and the values it replaced (Undo).
	MemoryLimit       string `bun:"memory_limit"        json:"memory_limit,omitempty"`
	FromMemoryLimit   string `bun:"from_memory_limit"   json:"from_memory_limit,omitempty"`
	FromMemoryRequest string `bun:"from_memory_request" json:"-"`

	BlastRadius BlastRadius         `bun:"blast_radius,type:jsonb" json:"blast_radius"`
	Evidence    []Evidence          `bun:"evidence,type:jsonb"     json:"evidence"`
	Checks      []VerificationCheck `bun:"checks,type:jsonb"       json:"checks"`
	Error       string              `bun:"error"                   json:"error,omitempty"`

	ProposedAt  time.Time  `bun:"proposed_at"  json:"proposed_at"`
	DecidedBy   string     `bun:"decided_by"   json:"decided_by,omitempty"`
	DecidedAt   *time.Time `bun:"decided_at"   json:"decided_at,omitempty"`
	Reason      string     `bun:"reason"       json:"reason,omitempty"`
	AppliedAt   *time.Time `bun:"applied_at"   json:"applied_at,omitempty"`
	VerifyUntil *time.Time `bun:"verify_until" json:"verify_until,omitempty"`
	FinishedAt  *time.Time `bun:"finished_at"  json:"finished_at,omitempty"`
	UndoneBy    string     `bun:"undone_by"    json:"undone_by,omitempty"`
	UndoneAt    *time.Time `bun:"undone_at"    json:"undone_at,omitempty"`
}

// BlastRadius is what a fix touches besides the problem it fixes, worked out
// before anyone approves it.
type BlastRadius struct {
	AppsAffected       []string    `json:"apps_affected"`
	OtherAppsUntouched bool        `json:"other_apps_untouched"`
	Pace               string      `json:"pace"`
	ExpectedDowntime   string      `json:"expected_downtime"`
	ChangesUndone      []ChangeRef `json:"changes_undone,omitempty"`
	// Migrations is "unknown" or "none": Tantilium can't see inside a
	// release, so it never claims a database change was undone.
	Migrations     string `json:"migrations"`
	MigrationsNote string `json:"migrations_note,omitempty"`
	ResourceChange string `json:"resource_change"`
	CostNote       string `json:"cost_note,omitempty"`
}

// ChangeRef is one deploy a rollback takes away.
type ChangeRef struct {
	Kind       string    `json:"kind"`
	Version    string    `json:"version,omitempty"`
	Image      string    `json:"image,omitempty"`
	Commit     string    `json:"commit,omitempty"`
	ActorEmail string    `json:"actor_email,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// VerificationCheck is one look at the app after a fix was applied.
type VerificationCheck struct {
	At        time.Time `json:"at"`
	Healthy   bool      `json:"healthy"`
	RolledOut bool      `json:"rolled_out"` // every ready copy runs the fix
	Ready     int       `json:"ready"`
	Desired   int       `json:"desired"`
	Summary   string    `json:"summary"`
}

// AppIncidentCounts is what happened to a cloudspace's app incidents in a
// period. Fixed means resolved after a fix a person approved succeeded;
// Manual means resolved any other way.
type AppIncidentCounts struct {
	Total                 int     `json:"total"`
	Open                  int     `json:"open"`
	Fixed                 int     `json:"fixed"`
	Manual                int     `json:"manual"`
	MeanResolutionMinutes float64 `json:"mean_resolution_minutes"`
}
