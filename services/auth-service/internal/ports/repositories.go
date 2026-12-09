package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudcredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/encryption"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/oauth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/otp"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/registry"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/session"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
)

// Common repository errors
var (
	ErrNotFound             = errors.New("resource not found")
	ErrUserNotFound         = errors.New("user not found")
	ErrSessionNotFound      = errors.New("session not found")
	ErrAPIKeyNotFound       = errors.New("api key not found")
	ErrTelemetryKeyNotFound = errors.New("telemetry ingest key not found")
	ErrRoleNotFound         = errors.New("role not found")
	ErrOTPNotFound          = errors.New("otp not found")
	ErrAppNotFound          = errors.New("app not found")
	ErrCloudNotFound        = errors.New("cloudspace not found")
	ErrTenantNotFound       = errors.New("tenant not found")
	ErrAlreadyExists        = errors.New("resource already exists")
	ErrInvalidToken         = errors.New("invalid token")
	ErrTokenExpired         = errors.New("token expired")
	ErrTokenRevoked         = errors.New("token revoked")

	ErrRegistryCredentialNotFound = errors.New("registry credential not found")
	ErrAICredentialNotFound       = errors.New("ai credential not found")
	ErrCloudCredentialNotFound    = errors.New("cloud credential not found")
)

// UserRepository defines the interface for user data persistence
type UserRepository interface {
	Create(ctx context.Context, user *user.User) (*user.User, error)
	GetByID(ctx context.Context, id uuid.UUID) (*user.User, error)
	GetByEmail(ctx context.Context, email string) (*user.User, error)
	GetByUsername(ctx context.Context, username string) (*user.User, error)
	Update(ctx context.Context, user *user.User) error
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context, limit, offset int) ([]*user.User, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*user.User, error)
	// CountByTenant counts a tenant's users (team seats, for plan limits).
	CountByTenant(ctx context.Context, tenantID uuid.UUID) (int, error)
	AssignRole(ctx context.Context, userID, roleID uuid.UUID) error
	RemoveRole(ctx context.Context, userID, roleID uuid.UUID) error
}

// SessionRepository defines the interface for session management
type SessionRepository interface {
	Create(ctx context.Context, session *session.Session) error
	GetByToken(ctx context.Context, token string) (*session.Session, error)
	GetByUserID(ctx context.Context, userID uuid.UUID) ([]*session.Session, error)
	Update(ctx context.Context, session *session.Session) error
	Revoke(ctx context.Context, token string) error
	RevokeAllForUser(ctx context.Context, userID uuid.UUID) error
	DeleteExpired(ctx context.Context) error
}

// APIKeyRepository defines the interface for API key management
type APIKeyRepository interface {
	Create(ctx context.Context, key *apikey.APIKey) error
	GetByHash(ctx context.Context, keyHash string) (*apikey.APIKey, error)
	GetByUserID(ctx context.Context, userID uuid.UUID) ([]*apikey.APIKey, error)
	Update(ctx context.Context, key *apikey.APIKey) error
	Revoke(ctx context.Context, id uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// OAuthRepository defines the interface for OAuth connections
type OAuthRepository interface {
	Create(ctx context.Context, conn *oauth.OAuthConnection) error
	GetByProviderID(ctx context.Context, provider oauth.OAuthProvider, providerID string) (*oauth.OAuthConnection, error)
	GetByUserID(ctx context.Context, userID uuid.UUID) ([]*oauth.OAuthConnection, error)
	Update(ctx context.Context, conn *oauth.OAuthConnection) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// OTPRepository defines the interface for OTP management
type OTPRepository interface {
	Create(ctx context.Context, otp *otp.OTP) error
	GetByCode(ctx context.Context, userID uuid.UUID, code string) (*otp.OTP, error)
	MarkAsUsed(ctx context.Context, id uuid.UUID) error
	DeleteExpired(ctx context.Context) error
}

// RoleRepository defines the interface for role management
type RoleRepository interface {
	Create(ctx context.Context, role *role.Role) error
	GetByID(ctx context.Context, id uuid.UUID) (*role.Role, error)
	GetByName(ctx context.Context, name string) (*role.Role, error)
	Update(ctx context.Context, role *role.Role) error
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context) ([]*role.Role, error)
	AddPermission(ctx context.Context, roleID uuid.UUID, perm *role.Permission) error
	RemovePermission(ctx context.Context, permissionID uuid.UUID) error
	ReplacePermissions(ctx context.Context, roleID uuid.UUID, perms []role.Permission) error
	ListUsers(ctx context.Context, roleID uuid.UUID, limit, offset int) ([]*user.User, error)
}

// EncryptionKeyRepository defines the interface for encryption key management
type EncryptionKeyRepository interface {
	Create(ctx context.Context, key *encryption.EncryptionKey) error
	GetByID(ctx context.Context, id uuid.UUID) (*encryption.EncryptionKey, error)
	GetByName(ctx context.Context, name string) (*encryption.EncryptionKey, error)
	GetActive(ctx context.Context) ([]*encryption.EncryptionKey, error)
	Update(ctx context.Context, key *encryption.EncryptionKey) error
	Rotate(ctx context.Context, id uuid.UUID) error
}

// CloudSpaceRepository defines the interface for cloudspace persistence
type CloudSpaceRepository interface {
	Create(ctx context.Context, space *cloudspace.CloudSpace) error
	GetByID(ctx context.Context, id uuid.UUID) (*cloudspace.CloudSpace, error)
	// ListByTenantID returns every CloudSpace belonging to a tenant --
	// List's non-admin branch uses this now that Tenant, not per-CloudSpace
	// ownership/membership, is the real visibility boundary.
	ListByTenantID(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*cloudspace.CloudSpace, error)
	// CountByTenantID counts a tenant's CloudSpaces (for plan limits).
	CountByTenantID(ctx context.Context, tenantID uuid.UUID) (int, error)
	GetDefaultForTenant(ctx context.Context, tenantID uuid.UUID) (*cloudspace.CloudSpace, error)
	// SetDefault marks cloudSpaceID as tenantID's default CloudSpace,
	// unsetting any other CloudSpace in that same tenant that was
	// previously default.
	SetDefault(ctx context.Context, cloudSpaceID, tenantID uuid.UUID) error
	List(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error)
	// ListWithBudget returns every tenant CloudSpace that has a budget cap.
	ListWithBudget(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error)
	Update(ctx context.Context, space *cloudspace.CloudSpace) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// TenantRepository defines the interface for tenant persistence. Tenant is
// the real customer/user boundary -- see internal/domain/tenant/tenant.go.
type TenantRepository interface {
	Create(ctx context.Context, t *tenant.Tenant) error
	GetByID(ctx context.Context, id uuid.UUID) (*tenant.Tenant, error)
	List(ctx context.Context, limit, offset int) ([]*tenant.Tenant, error)
	Update(ctx context.Context, t *tenant.Tenant) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// RegistryCredentialRepository defines the interface for per-tenant
// self-hosted-OCI-registry credential persistence (see
// internal/domain/registry). GetByUsername matches either the push or the
// pull username -- callers determine which one matched by comparing
// against the returned credential's own PushUsername/PullUsername fields.
type RegistryCredentialRepository interface {
	Create(ctx context.Context, cred *registry.RegistryCredential) error
	GetByTenantID(ctx context.Context, tenantID uuid.UUID) (*registry.RegistryCredential, error)
	GetByUsername(ctx context.Context, username string) (*registry.RegistryCredential, error)
}

// AICredentialRepository defines the interface for AI-provider (Anthropic)
// credential persistence (see internal/domain/aicredential). GetPlatform
// and GetByTenantID both return ErrAICredentialNotFound when no row
// exists -- a normal, expected case (no key configured yet), not an
// error callers should treat as unexpected.
type AICredentialRepository interface {
	GetPlatform(ctx context.Context, provider string) (*aicredential.Credential, error)
	GetByTenantID(ctx context.Context, tenantID uuid.UUID, provider string) (*aicredential.Credential, error)
	Upsert(ctx context.Context, cred *aicredential.Credential) error
	Delete(ctx context.Context, id uuid.UUID) error
	RecordUsage(ctx context.Context, event *aicredential.UsageEvent) error
	// SumUsageSince returns total requests and total tokens (input+output)
	// recorded for a tenant+provider since the given time -- used by
	// Resolve's quota check.
	SumUsageSince(ctx context.Context, tenantID uuid.UUID, provider string, since time.Time) (requests int, tokens int64, err error)
}

// CloudCredentialRepository defines the interface for cloud-provider
// credential persistence (see internal/domain/cloudcredential). Platform
// scope only -- no tenant dimension, unlike AICredentialRepository. A
// provider can have more than one row (e.g. distinct AWS accounts) --
// callers select a specific one by ID (cluster-provisioner's
// ProvisioningSpec.CredentialRef), so there is no per-provider uniqueness
// constraint. GetByID returns ErrCloudCredentialNotFound when no row
// exists.
type CloudCredentialRepository interface {
	GetByID(ctx context.Context, id uuid.UUID) (*cloudcredential.Credential, error)
	List(ctx context.Context, provider string) ([]*cloudcredential.Credential, error)
	Create(ctx context.Context, cred *cloudcredential.Credential) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// AppRepository defines the interface for application (app) persistence
type AppRepository interface {
	Create(ctx context.Context, appObj *app.App) error
	GetByID(ctx context.Context, id uuid.UUID) (*app.App, error)
	List(ctx context.Context, limit, offset int) ([]*app.App, error)
	ListByCloudSpace(ctx context.Context, spaceID uuid.UUID, limit, offset int) ([]*app.App, error)
	Update(ctx context.Context, appObj *app.App) error
	Delete(ctx context.Context, id uuid.UUID) error

	AssignUser(ctx context.Context, appID, userID uuid.UUID) error
	RemoveUser(ctx context.Context, appID, userID uuid.UUID) error
	IsUserAssigned(ctx context.Context, appID, userID uuid.UUID) (bool, error)
	ListUsers(ctx context.Context, appID uuid.UUID, limit, offset int) ([]*user.User, error)
	ListAppsForUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*app.App, error)
}

// TelemetryKeyRepository stores tenant telemetry ingest keys.
type TelemetryKeyRepository interface {
	Create(ctx context.Context, key *telemetrykey.Key) error
	ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*telemetrykey.Key, error)
	// GetActiveByHash returns ErrTelemetryKeyNotFound for an unknown or revoked key.
	GetActiveByHash(ctx context.Context, keyHash string) (*telemetrykey.Key, error)
	// Revoke revokes id only if it belongs to tenantID; ErrTelemetryKeyNotFound otherwise.
	Revoke(ctx context.Context, tenantID, id uuid.UUID) error
	TouchLastUsed(ctx context.Context, id uuid.UUID, at time.Time) error
}
