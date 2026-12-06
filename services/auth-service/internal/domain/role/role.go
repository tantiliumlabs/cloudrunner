package role

import (
	"time"

	"github.com/google/uuid"
)

// Role had no json tags at all until this fix -- same bug as User (see the
// comment on that struct): every handler returning one directly serialized
// Go's default capitalized field names, not the lowercase snake_case shape
// documented in swagger. The frontend (lib/authAdminApi.ts's roleId/
// roleName/etc.) already defensively checks both forms, so fixing this is
// safe and doesn't require a frontend change.
type Role struct {
	ID          uuid.UUID    `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	Name        string       `bun:"name,notnull,unique" json:"name"`
	Description string       `bun:"description" json:"description"`
	Permissions []Permission `bun:"rel:has-many,join:id=role_id" json:"permissions,omitempty"`
	CreatedAt   time.Time    `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt   time.Time    `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

func (*Role) TableName() string {
	return "roles"
}

type Permission struct {
	ID        uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	RoleID    uuid.UUID `bun:"role_id,type:uuid,notnull" json:"role_id"`
	Resource  string    `bun:"resource,notnull" json:"resource"`
	Action    string    `bun:"action,notnull" json:"action"` // read, write, delete, execute
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

func (*Permission) TableName() string {
	return "permissions"
}
