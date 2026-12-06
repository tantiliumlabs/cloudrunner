package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type CausalFactor struct {
	Factor     string  `json:"factor"`
	Confidence float64 `json:"confidence"`
	Evidence   string  `json:"evidence"`
	// EvidenceIDs point into RCAReport.Evidence (incident-scoped reports only).
	EvidenceIDs []string `json:"evidence_ids,omitempty"`
}

// Evidence is one checkable fact an incident-scoped report rests on.
type Evidence struct {
	ID    string `json:"id"`    // e1, e2, ... within one report
	Kind  string `json:"kind"`  // instance | image | replicas | signal | change | logs
	Label string `json:"label"` // shown to the tenant
	Ref   string `json:"ref"`   // e.g. pod/<namespace>/<name>, event/<id>
	URL   string `json:"url,omitempty"`
}

// Report scopes.
const (
	ScopeCluster  = ""         // cluster-wide signals (the original behaviour)
	ScopeIncident = "incident" // only the incident's own app, events and logs
)

type RCAReport struct {
	bun.BaseModel `bun:"table:rca.reports,alias:r"`

	ID                  string         `bun:"id,pk"                json:"id"`
	IncidentID          string         `bun:"incident_id"          json:"incident_id"`
	RootCause           string         `bun:"root_cause"           json:"root_cause"`
	ContributingFactors []CausalFactor `bun:"contributing_factors,type:jsonb" json:"contributing_factors"`
	Confidence          float64        `bun:"confidence"           json:"confidence"`
	Timeline            string         `bun:"timeline"             json:"timeline"`
	Evidence            []Evidence     `bun:"evidence,type:jsonb"  json:"evidence"`
	Scope               string         `bun:"scope"                json:"scope,omitempty"`
	GeneratedAt         time.Time      `bun:"generated_at"         json:"generated_at"`
}

type ChangeEvent struct {
	bun.BaseModel `bun:"table:rca.change_events,alias:ce"`

	ID          string    `bun:"id,pk"       json:"id"`
	ClusterID   string    `bun:"cluster_id"  json:"cluster_id"`
	Type        string    `bun:"type"        json:"type"` // deployment|config|scale|node
	Resource    string    `bun:"resource"    json:"resource"`
	Namespace   string    `bun:"namespace"   json:"namespace"`
	Description string    `bun:"description" json:"description"`
	Author      string    `bun:"author"      json:"author"`
	OccurredAt  time.Time `bun:"occurred_at" json:"occurred_at"`
}
