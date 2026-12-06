package cloudspace

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type CloudSpace struct {
	bun.BaseModel `bun:"table:cloudspaces,alias:cloud_space"`
	ID            uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"space_id"`
	SpaceName     string    `bun:"space_name,notnull,unique" json:"space_name"`
	CPU           int       `bun:"cpu,notnull,default:0" json:"cpu"`
	Memory        int       `bun:"memory,notnull,default:0" json:"memory"`
	// CreatedByUserID is audit metadata ("who clicked New Space") -- NOT an
	// authorization key. TenantID is the real parenting/authorization key;
	// the JSON key stays "owner_id" for wire compatibility with existing
	// clients that just display it.
	CreatedByUserID *uuid.UUID `bun:"created_by_user_id,type:uuid" json:"owner_id,omitempty"`
	TenantID        *uuid.UUID `bun:"tenant_id,type:uuid" json:"tenant_id,omitempty"`
	VClusterID      string     `bun:"vcluster_id,notnull,default:''" json:"vcluster_id"`
	Status          string     `bun:"status,notnull,default:'active'" json:"status"`
	IsDefault       bool       `bun:"is_default,notnull,default:false" json:"is_default"`
	// Settings (migration 031) -- see settings.go for allowed values.
	Provider                    string     `bun:"provider,notnull,default:'aws'" json:"provider"`
	Region                      string     `bun:"region,notnull,default:''" json:"region"`
	BudgetCapCents              *int64     `bun:"budget_cap_cents" json:"budget_cap_cents"`
	BudgetCurrency              string     `bun:"budget_currency,notnull,default:'GBP'" json:"budget_currency"`
	BudgetMode                  string     `bun:"budget_mode,notnull,default:'alert'" json:"budget_mode"`
	BudgetAlertPcts             []int      `bun:"budget_alert_pcts,array" json:"budget_alert_pcts"`
	ReportHourlyRateCents       *int64     `bun:"report_hourly_rate_cents" json:"report_hourly_rate_cents"`
	ReportManualIncidentMinutes *int       `bun:"report_manual_incident_minutes" json:"report_manual_incident_minutes"`
	ReportManualDeployMinutes   *int       `bun:"report_manual_deploy_minutes" json:"report_manual_deploy_minutes"`
	CreatedAt                   time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt                   time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	DeletedAt                   *time.Time `bun:"deleted_at,soft_delete" json:"deleted_at,omitempty"`

	// Placement (migration 032): where this cloudspace's environments run by
	// default -- PlacementTKS, or PlacementCluster with PlacementClusterID
	// naming a tenant-owned workload cluster in kubeopera-api.
	PlacementType      string `bun:"placement_type,notnull,default:'tks'" json:"placement_type"`
	PlacementClusterID string `bun:"placement_cluster_id,notnull,default:''" json:"placement_cluster_id,omitempty"`
}

// Placement types (cloudspaces.placement_type).
const (
	PlacementTKS     = "tks"
	PlacementCluster = "cluster"
)

func (*CloudSpace) TableName() string {
	return "cloudspaces"
}
