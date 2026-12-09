package postgres

import (
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

// Repositories aggregates all repository implementations
type Repositories struct {
	User               ports.UserRepository
	Session            ports.SessionRepository
	APIKey             ports.APIKeyRepository
	OAuth              ports.OAuthRepository
	OTP                ports.OTPRepository
	Role               ports.RoleRepository
	EncryptionKey      ports.EncryptionKeyRepository
	CloudSpace         ports.CloudSpaceRepository
	App                ports.AppRepository
	Tenant             ports.TenantRepository
	RegistryCredential ports.RegistryCredentialRepository
	AICredential       ports.AICredentialRepository
	CloudCredential    ports.CloudCredentialRepository
	TelemetryKey       ports.TelemetryKeyRepository
}

// NewRepositories creates all repository implementations
func NewRepositories(db *bun.DB) *Repositories {
	return &Repositories{
		User:               NewUserRepository(db),
		Session:            NewSessionRepository(db),
		APIKey:             NewAPIKeyRepository(db),
		OAuth:              NewOAuthRepository(db),
		OTP:                NewOTPRepository(db),
		Role:               NewRoleRepository(db),
		EncryptionKey:      NewEncryptionKeyRepository(db),
		CloudSpace:         NewCloudSpaceRepository(db),
		App:                NewAppRepository(db),
		Tenant:             NewTenantRepository(db),
		RegistryCredential: NewRegistryCredentialRepository(db),
		AICredential:       NewAICredentialRepository(db),
		CloudCredential:    NewCloudCredentialRepository(db),
		TelemetryKey:       NewTelemetryKeyRepository(db),
	}
}
