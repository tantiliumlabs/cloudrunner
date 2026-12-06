package tenant

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// Tenant is the real customer/user boundary: one per customer, created
// alongside their User at signup. Super Admin users belong to no Tenant
// (users.tenant_id is NULL for them). CloudSpaces are pure infra/billing
// containers parented under a Tenant via cloudspaces.tenant_id -- who's
// allowed to administer a Tenant is expressed via the "Tenant Admin" role
// on user_roles, not a column here, so multiple admins are possible
// without a schema change.
type Tenant struct {
	bun.BaseModel `bun:"table:tenants,alias:tenant"`
	ID            uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantName    string     `bun:"tenant_name,notnull" json:"tenant_name"`
	CreatedAt     time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt     time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	DeletedAt     *time.Time `bun:"deleted_at,soft_delete" json:"deleted_at,omitempty"`
}
