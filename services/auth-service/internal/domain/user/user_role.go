package user

import (
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
)

// UserRole represents the many-to-many relationship between users and roles
type UserRole struct {
	UserID    uuid.UUID  `bun:"user_id,pk"`
	User      *User      `bun:"rel:belongs-to,join:user_id=id"`
	RoleID    uuid.UUID  `bun:"role_id,pk"`
	Role      *role.Role `bun:"rel:belongs-to,join:role_id=id"`
	CreatedAt time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp"`
}

func (*UserRole) TableName() string {
	return "user_roles"
}
