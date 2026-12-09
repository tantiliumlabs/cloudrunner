package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// Spend limit scopes. Any other scope is a tenant ID.
const (
	ScopePlatform      = "platform"
	ScopeTenantDefault = "tenant_default"
)

// SpendLimit is a monthly AI spend cap set by platform staff. It overrides
// the env defaults; MonthlyUSD 0 means no cap.
type SpendLimit struct {
	bun.BaseModel `bun:"table:agents.spend_limits"`
	Scope         string    `bun:"scope,pk" json:"scope"`
	MonthlyUSD    float64   `bun:"monthly_usd" json:"monthly_usd"`
	UpdatedBy     string    `bun:"updated_by" json:"updated_by,omitempty"`
	UpdatedAt     time.Time `bun:"updated_at" json:"updated_at"`
}
