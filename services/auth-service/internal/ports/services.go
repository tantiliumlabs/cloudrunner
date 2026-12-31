package ports

import (
	"strings"
	"context"
	"time"

	"github.com/google/uuid"
)

// TokenService defines the interface for token generation and validation
type TokenService interface {
	GenerateAccessToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error)
	GenerateRefreshToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error)
	ValidateToken(ctx context.Context, token string) (*TokenClaims, error)
	RefreshAccessToken(ctx context.Context, refreshToken string) (string, string, error)
}

type TokenClaims struct {
	UserID      uuid.UUID
	Email       string
	AppID       uuid.UUID
	AppName     string
	Roles       []string
	Permissions []string
	TenantID    string
	UserType    string
}

// RegistryAccessEntry is one grant in a Docker Registry v2 token-auth
// JWT's "access" claim -- see
// https://distribution.github.io/distribution/spec/auth/token/.
type RegistryAccessEntry struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

// RegistryTokenService issues short-lived RS256 JWTs for KubeOpera's
// self-hosted OCI registry. Deliberately a separate interface/trust domain
// from TokenService (user-session JWTs) -- a leaked registry-token signing
// key only ever grants scoped image pulls/pushes, never user-session
// impersonation. Pure signing only: this does not decide WHAT access to
// grant (application/registry.Service does, since that decision depends
// on which tenant's credential authenticated -- see its IssueToken).
type RegistryTokenService interface {
	IssueToken(subject, service string, access []RegistryAccessEntry) (token string, expiresAt time.Time, err error)
}

// CryptoService defines the interface for encryption/decryption
type CryptoService interface {
	Encrypt(ctx context.Context, plaintext []byte, keyID uuid.UUID) ([]byte, error)
	Decrypt(ctx context.Context, ciphertext []byte, keyID uuid.UUID) ([]byte, error)
	Hash(ctx context.Context, data string) (string, error)
	GenerateAPIKey(ctx context.Context) (key, hash string, err error)
	VerifyCertificate(ctx context.Context, certPEM []byte) (bool, error)
}

// OTPService defines the interface for OTP generation and validation
type OTPService interface {
	GenerateTOTP(ctx context.Context, secret string) (string, error)
	ValidateTOTP(ctx context.Context, secret, code string) (bool, error)
	GenerateSecret(ctx context.Context) (string, error)
	GenerateEmailOTP(ctx context.Context, userID uuid.UUID) (string, error)
	ValidateEmailOTP(ctx context.Context, userID uuid.UUID, code string) (bool, error)
	GenerateQRCode(ctx context.Context, secret, email string) ([]byte, error)
}

// OAuthService defines the interface for OAuth2 operations
type OAuthService interface {
	GetAuthURL(ctx context.Context, provider, state string) (string, error)
	ExchangeCode(ctx context.Context, provider, code string) (*OAuthTokens, error)
	GetUserInfo(ctx context.Context, provider, accessToken string) (*OAuthUserInfo, error)
}

type OAuthTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
}

type OAuthUserInfo struct {
	ProviderID string
	Email      string
	Name       string
	Picture    string
}

// KeycloakService defines the interface for Keycloak integration
type KeycloakService interface {
	CreateUser(ctx context.Context, email, username, password string) (string, error)
	GetUser(ctx context.Context, userID string) (*KeycloakUser, error)
	UpdateUser(ctx context.Context, userID string, updates map[string]interface{}) error
	DeleteUser(ctx context.Context, userID string) error
	AssignRole(ctx context.Context, userID, roleName string) error
	ValidateToken(ctx context.Context, token string) (bool, error)
}

type KeycloakUser struct {
	ID       string
	Username string
	Email    string
	Enabled  bool
}

// EmailService defines the interface for email operations
type EmailService interface {
	SendOTP(ctx context.Context, email, code string) error
	SendPasswordReset(ctx context.Context, email, resetLink string) error
	SendVerification(ctx context.Context, email, verifyLink string) error
}

// CacheService defines the interface for caching
type CacheService interface {
	Set(ctx context.Context, key string, value interface{}, ttl int) error
	Get(ctx context.Context, key string, dest interface{}) error
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
	// IncrementWithExpiry atomically increments key and returns the new
	// count, setting ttl (seconds) on the key if this is its first
	// increment. Used for rate limiting.
	IncrementWithExpiry(ctx context.Context, key string, ttl int) (int64, error)
}

// Mailer emails one-time codes to the person who owns the address. Codes go
// only by email: an API response that carried one would let anyone who knows
// an address verify it or reset its password.
// Each email takes the Site the person is using: it decides the email's look
// and where its links go.
type Mailer interface {
	// SendVerificationCode emails code to a new account's address; userID
	// goes into the link to the site's verify page.
	SendVerificationCode(ctx context.Context, site Site, to, firstName, lastName, userID, code string) error
	SendPasswordResetCode(ctx context.Context, site Site, to, code string) error
	// SendWelcome greets a user whose address has just been verified.
	SendWelcome(ctx context.Context, site Site, to, firstName, lastName, username string) error
}

// Site is the website a person signs up or resets a password on.
type Site string

const (
	// SitePlatform is the Tantilium platform, the default.
	SitePlatform Site = ""
	// SiteLearning is Tantilium Learning.
	SiteLearning Site = "learning"
)

// ParseSite reads a request's site field. Anything it doesn't know is the
// platform, so a request can't name an arbitrary site.
func ParseSite(value string) Site {
	if strings.EqualFold(strings.TrimSpace(value), string(SiteLearning)) {
		return SiteLearning
	}
	return SitePlatform
}
