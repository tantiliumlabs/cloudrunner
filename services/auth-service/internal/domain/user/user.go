package user

import (
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/session"
	"golang.org/x/crypto/bcrypt"
)

// User had no json tags at all until this fix -- every handler that
// returns one directly (app_handler/cloudspace_handler ListUsers,
// role_handler, user_handler, oauth_handler) was serializing Go's default
// capitalized field names (Email, FirstName, ...), not the lowercase
// snake_case shape every one of those handlers' own swagger docs already
// document, and was leaking PasswordHash/MFASecret to any caller. Confirmed
// live via the CloudSpace-members panel rendering blank rows; confirmed
// pre-existing (not something this fix introduces new risk for) via
// lib/authAdminApi.ts on the frontend already defensively checking
// `u.first_name ?? u.FirstName` -- i.e. this exact bug was already known
// and worked around at the call site rather than fixed at the source.
type User struct {
	ID           uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	Email        string    `bun:"email,notnull,unique" json:"email"`
	Username     string    `bun:"username,notnull,unique" json:"username"`
	PasswordHash string    `bun:"password_hash,notnull" json:"-"`
	FirstName    string    `bun:"first_name" json:"first_name"`
	LastName     string    `bun:"last_name" json:"last_name"`
	IsActive     bool      `bun:"is_active,default:true" json:"is_active"`
	IsVerified   bool      `bun:"is_verified,default:false" json:"is_verified"`
	MFAEnabled   bool      `bun:"mfa_enabled,default:false" json:"mfa_enabled"`
	MFASecret    string    `bun:"mfa_secret" json:"-"`
	// TenantID is NULL for Super Admin (platform-wide, no tenant); every
	// Customer has exactly one. Not yet load-bearing -- see the Tenant
	// re-architecture plan for the migration/claims-sourcing step that
	// makes this authoritative.
	TenantID  *uuid.UUID        `bun:"tenant_id,type:uuid" json:"tenant_id,omitempty"`
	Roles     []role.Role       `bun:"m2m:user_roles,join:User=Role" json:"roles,omitempty"`
	Sessions  []session.Session `bun:"rel:has-many,join:id=user_id" json:"-"`
	CreatedAt time.Time         `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time         `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	DeletedAt *time.Time        `bun:"deleted_at,soft_delete" json:"deleted_at,omitempty"`
}

// TableName specifies the table name for Bun ORM
func (*User) TableName() string {
	return "users"
}

func (userEntity *User) SetPassword(password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	userEntity.PasswordHash = string(hash)
	return nil
}

func (userEntity *User) CheckPassword(password string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(userEntity.PasswordHash), []byte(password))
	return err == nil
}
