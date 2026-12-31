package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/cache"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/session"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"go.uber.org/zap"
)

const (
	// loginRateLimitMax is how many login attempts (successful or not) a
	// single email may make within loginRateLimitWindow before further
	// attempts are rejected outright, closing the brute-force gap left by
	// bcrypt cost alone.
	loginRateLimitMax    = 10
	loginRateLimitWindow = 15 * 60 // seconds

	registerRateLimitMax    = 5
	registerRateLimitWindow = 60 * 60 // seconds

	// codeSendMax is how many verification or reset emails one address may
	// be sent within codeSendWindow.
	codeSendMax    = 5
	codeSendWindow = 60 * 60 // seconds
	// codeCheckMax is how many codes may be tried for one user within
	// codeCheckWindow, right or wrong. Codes are 6 digits and live for 10
	// minutes, so without a cap they can be guessed.
	codeCheckMax    = 10
	codeCheckWindow = 15 * 60 // seconds
)

var (
	ErrInvalidCredentials   = errors.New("invalid credentials")
	ErrUserAlreadyExists    = errors.New("user already exists")
	ErrAppIDRequired        = errors.New("app_id is required")
	ErrInvalidApp           = errors.New("invalid app")
	ErrAppAssignmentFailed  = errors.New("failed to assign user to app")
	ErrRoleAssignmentFailed = errors.New("failed to assign role")
	ErrMFARequired          = errors.New("mfa required")
	ErrMFANotEnabled        = errors.New("mfa not enabled")
	ErrInvalidMFACode       = errors.New("invalid mfa code")
	ErrUserNotFound         = errors.New("user not found")
	ErrInvalidToken         = errors.New("invalid token")
	ErrEmailNotVerified     = errors.New("email not verified")
	ErrInvalidVerification  = errors.New("invalid verification code")
	ErrUserNotLinked        = errors.New("user not linked")
	ErrTooManyAttempts      = errors.New("too many attempts, please try again later")
)

type Service struct {
	userRepo    ports.UserRepository
	sessionRepo ports.SessionRepository
	tokenSvc    ports.TokenService
	otpSvc      ports.OTPService
	cacheSvc    ports.CacheService
	roleRepo    ports.RoleRepository
	appRepo     ports.AppRepository
	cloudRepo   ports.CloudSpaceRepository
	tenantRepo  ports.TenantRepository
	mailer      ports.Mailer
	logger      *zap.Logger
}

// ErrEmailNotSent means a code was made but its email could not be sent.
var ErrEmailNotSent = errors.New("the email could not be sent")

// WithMailer sets how one-time codes are emailed. Without one, no code can
// reach anyone, so verification and password reset can't be finished.
func (authService *Service) WithMailer(mailer ports.Mailer, logger *zap.Logger) *Service {
	authService.mailer = mailer
	authService.logger = logger
	return authService
}

func (authService *Service) log() *zap.Logger {
	if authService.logger == nil {
		return zap.NewNop()
	}
	return authService.logger
}

// overLimit counts one more use of key and says whether it went past max.
// If the cache can't be reached the request is let through, as for login.
func (authService *Service) overLimit(ctx context.Context, key string, max int64, window int) bool {
	attempts, err := authService.cacheSvc.IncrementWithExpiry(ctx, cache.RateLimitKey(key), window)
	return err == nil && attempts > max
}

func NewService(
	userRepo ports.UserRepository,
	sessionRepo ports.SessionRepository,
	tokenSvc ports.TokenService,
	otpSvc ports.OTPService,
	cacheSvc ports.CacheService,
	roleRepo ports.RoleRepository,
	appRepo ports.AppRepository,
	cloudRepo ports.CloudSpaceRepository,
	tenantRepo ports.TenantRepository,
) *Service {
	return &Service{
		userRepo:    userRepo,
		sessionRepo: sessionRepo,
		tokenSvc:    tokenSvc,
		otpSvc:      otpSvc,
		cacheSvc:    cacheSvc,
		roleRepo:    roleRepo,
		appRepo:     appRepo,
		cloudRepo:   cloudRepo,
		tenantRepo:  tenantRepo,
	}
}

type RegisterRequest struct {
	Email      string    `json:"email"`
	Username   string    `json:"username"`
	Password   string    `json:"password"`
	FirstName  string    `json:"first_name"`
	LastName   string    `json:"last_name"`
	AppID      uuid.UUID `json:"app_id"`
	TenantName string    `json:"tenant_name"`
}

func (request *RegisterRequest) UnmarshalJSON(data []byte) error {
	type payload struct {
		Email           string `json:"email"`
		Username        string `json:"username"`
		Password        string `json:"password"`
		FirstName       string `json:"first_name"`
		FirstNameCamel  string `json:"firstName"`
		LastName        string `json:"last_name"`
		LastNameCamel   string `json:"lastName"`
		AppID           string `json:"app_id"`
		AppIDCamel      string `json:"appId"`
		TenantName      string `json:"tenant_name"`
		TenantNameCamel string `json:"tenantName"`
	}

	var decoded payload
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	request.Email = decoded.Email
	request.Username = decoded.Username
	request.Password = decoded.Password

	if decoded.FirstName != "" {
		request.FirstName = decoded.FirstName
	} else {
		request.FirstName = decoded.FirstNameCamel
	}

	if decoded.LastName != "" {
		request.LastName = decoded.LastName
	} else {
		request.LastName = decoded.LastNameCamel
	}

	if decoded.TenantName != "" {
		request.TenantName = decoded.TenantName
	} else {
		request.TenantName = decoded.TenantNameCamel
	}

	appIDValue := decoded.AppID
	if appIDValue == "" {
		appIDValue = decoded.AppIDCamel
	}

	if appIDValue == "" {
		request.AppID = uuid.Nil
		return nil
	}

	parsedAppID, err := uuid.Parse(appIDValue)
	if err != nil {
		return err
	}

	request.AppID = parsedAppID
	return nil
}

type LoginRequest struct {
	Email    string    `json:"email"`
	Password string    `json:"password"`
	MFACode  string    `json:"mfa_code"`
	AppID    uuid.UUID `json:"app_id"`
}

func (request *LoginRequest) UnmarshalJSON(data []byte) error {
	type payload struct {
		Email        string `json:"email"`
		Password     string `json:"password"`
		MFACode      string `json:"mfa_code"`
		MFACodeCamel string `json:"mfaCode"`
		AppID        string `json:"app_id"`
		AppIDCamel   string `json:"appId"`
	}

	var decoded payload
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	request.Email = decoded.Email
	request.Password = decoded.Password

	if decoded.MFACode != "" {
		request.MFACode = decoded.MFACode
	} else {
		request.MFACode = decoded.MFACodeCamel
	}

	appIDValue := decoded.AppID
	if appIDValue == "" {
		appIDValue = decoded.AppIDCamel
	}

	if appIDValue == "" {
		request.AppID = uuid.Nil
		return nil
	}

	parsedAppID, err := uuid.Parse(appIDValue)
	if err != nil {
		return err
	}

	request.AppID = parsedAppID
	return nil
}

type LoginResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	User         *UserDTO `json:"user"`
	MFARequired  bool     `json:"mfa_required"`
}

type UserDTO struct {
	// include both keys so older/newer frontends don’t break
	ID         uuid.UUID `json:"id"`
	UserID     uuid.UUID `json:"user_id"`
	Email      string    `json:"email"`
	Username   string    `json:"username"`
	FirstName  string    `json:"first_name"`
	LastName   string    `json:"last_name"`
	IsVerified bool      `json:"is_verified"`
	MFAEnabled bool      `json:"mfa_enabled"`
	UserType   string    `json:"user_type"`
	TenantID   string    `json:"tenant_id"`
}

func (authService *Service) Register(ctx context.Context, req RegisterRequest) (*UserDTO, error) {

	if req.AppID == uuid.Nil {
		return nil, ErrAppIDRequired
	}

	rateLimitID := strings.ToLower(strings.TrimSpace(req.Email))
	attempts, err := authService.cacheSvc.IncrementWithExpiry(ctx, cache.RateLimitKey("register:"+rateLimitID), registerRateLimitWindow)
	if err == nil && attempts > registerRateLimitMax {
		return nil, ErrTooManyAttempts
	}

	if _, err := authService.appRepo.GetByID(ctx, req.AppID); err != nil {
		return nil, ErrInvalidApp
	}

	// Check if user exists
	existing, _ := authService.userRepo.GetByEmail(ctx, req.Email)

	if existing != nil {

		if err := authService.ensureCustomerRole(ctx, existing.ID); err != nil {
			return nil, err
		}

		if err := authService.appRepo.AssignUser(ctx, req.AppID, existing.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
			return nil, ErrAppAssignmentFailed
		}

		return authService.toUserDTO(existing), nil
	}

	// Create the Tenant first (a returning user re-registering for a
	// different AppID hits the existing != nil branch above and never
	// reaches here, so this never mints a second Tenant for someone who
	// already has one).
	newTenant := &tenant.Tenant{TenantName: defaultTenantName(req.TenantName, req.FirstName, req.LastName, req.Username)}
	if err := authService.tenantRepo.Create(ctx, newTenant); err != nil {
		return nil, fmt.Errorf("failed to create tenant: %w", err)
	}

	// Create user
	userEntity := &user.User{
		Email:     req.Email,
		Username:  req.Username,
		FirstName: req.FirstName,
		LastName:  req.LastName,
		IsActive:  true,
		TenantID:  &newTenant.ID,
	}

	if err := userEntity.SetPassword(req.Password); err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	createdUser, err := authService.userRepo.Create(ctx, userEntity)

	if err != nil {
		return nil, fmt.Errorf("failed to create user: %w", err)
	}

	userEntity = createdUser

	if err := authService.ensureCustomerRole(ctx, userEntity.ID); err != nil {
		return nil, err
	}

	// The signup user is automatically their new tenant's first admin, so
	// they can immediately create/manage further tenant users.
	if err := authService.ensureTenantAdminRole(ctx, userEntity.ID); err != nil {
		return nil, err
	}

	if err := authService.appRepo.AssignUser(ctx, req.AppID, userEntity.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
		return nil, ErrAppAssignmentFailed
	}

	return authService.toUserDTO(userEntity), nil
}

// BootstrapSuperAdminRequest is what the internal, API-key-gated
// /internal/bootstrap/super-admin endpoint accepts (see cmd/server's
// route registration). Never exposed as a public/session-authenticated
// route -- only a trusted caller (the umbrella Helm chart's post-install
// hook Job) ever calls this.
type BootstrapSuperAdminRequest struct {
	Email    string
	Username string
	Password string
}

// BootstrapSuperAdmin replaces migration 011_seed_super_admin.sql's own
// hardcoded upsert (a real, operator-specific email/bcrypt-hash
// literal that would otherwise get seeded into every fresh customer
// database -- Phase 16, Tier 4) with the same upsert-by-email shape,
// callable at any time rather than fixed at migration time. Deliberately
// mirrors Register's own user-creation shape (SetPassword, userRepo.Create/
// Update, ensure-role-then-assign) rather than a hand-rolled SQL upsert --
// this IS a real API-driven account creation/update, not a schema-apply
// step, and reusing the same path this codebase already trusts for that
// is more defensible than a second, parallel implementation.
//
// Unlike a Customer/Tenant Admin, the resulting user has TenantID == nil
// (platform-wide, no tenant -- see user.User's own doc comment) and is
// assigned the "Super Admin" role, not "Customer"/"Tenant Admin". Safe to
// call more than once (idempotent upsert-by-email, matching the original
// migration's ON CONFLICT semantics) -- also doubles as a real "reset a
// lost super-admin password" mechanism, not just a first-install seed.
func (authService *Service) BootstrapSuperAdmin(ctx context.Context, req BootstrapSuperAdminRequest) (*UserDTO, error) {
	email := strings.TrimSpace(strings.ToLower(req.Email))
	if email == "" || req.Username == "" || req.Password == "" {
		return nil, fmt.Errorf("email, username, and password are all required")
	}

	existing, _ := authService.userRepo.GetByEmail(ctx, email)

	var userEntity *user.User
	if existing != nil {
		existing.Username = req.Username
		existing.IsActive = true
		existing.IsVerified = true
		if err := existing.SetPassword(req.Password); err != nil {
			return nil, fmt.Errorf("failed to hash password: %w", err)
		}
		if err := authService.userRepo.Update(ctx, existing); err != nil {
			return nil, fmt.Errorf("failed to update super admin user: %w", err)
		}
		userEntity = existing
	} else {
		newUser := &user.User{
			Email:      email,
			Username:   req.Username,
			IsActive:   true,
			IsVerified: true,
			// TenantID left nil -- a platform-wide Super Admin, not scoped
			// to any one tenant.
		}
		if err := newUser.SetPassword(req.Password); err != nil {
			return nil, fmt.Errorf("failed to hash password: %w", err)
		}
		created, err := authService.userRepo.Create(ctx, newUser)
		if err != nil {
			return nil, fmt.Errorf("failed to create super admin user: %w", err)
		}
		userEntity = created
	}

	roleEntity, err := authService.roleRepo.GetByName(ctx, "Super Admin")
	if err != nil {
		return nil, fmt.Errorf("Super Admin role not found (migration 011 should have seeded it): %w", err)
	}
	if err := authService.userRepo.AssignRole(ctx, userEntity.ID, roleEntity.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
		return nil, ErrRoleAssignmentFailed
	}

	return authService.toUserDTO(userEntity), nil
}

// defaultTenantName picks a Tenant name when the caller didn't supply one
// explicitly, matching the naming convention migration 021 used for the
// auto-migrated data.
func defaultTenantName(requested, firstName, lastName, username string) string {
	if trimmed := strings.TrimSpace(requested); trimmed != "" {
		return trimmed
	}
	if fullName := strings.TrimSpace(firstName + " " + lastName); fullName != "" {
		return fullName + "'s Tenant"
	}
	return username + "'s Tenant"
}

func (authService *Service) Login(ctx context.Context, req LoginRequest) (*LoginResponse, error) {

	if req.AppID == uuid.Nil {
		return nil, ErrAppIDRequired
	}

	rateLimitID := strings.ToLower(strings.TrimSpace(req.Email))
	attempts, err := authService.cacheSvc.IncrementWithExpiry(ctx, cache.RateLimitKey("login:"+rateLimitID), loginRateLimitWindow)
	if err == nil && attempts > loginRateLimitMax {
		return nil, ErrTooManyAttempts
	}

	appEntity, err := authService.appRepo.GetByID(ctx, req.AppID)
	if err != nil {
		return nil, ErrInvalidApp
	}

	// Get user
	userEntity, err := authService.userRepo.GetByEmail(ctx, req.Email)
	if err != nil {
		return nil, ErrUserNotFound
	}

	// Super Admins administer the whole system, so they have implicit access
	// to every app in the apps table rather than needing an explicit
	// app_users row per app the way ordinary customers do.
	if !authService.hasRole(userEntity, "Super Admin") {
		assigned, err := authService.appRepo.IsUserAssigned(ctx, req.AppID, userEntity.ID)
		if err != nil || !assigned {
			return nil, ErrInvalidCredentials
		}
	}

	// Check password
	if !userEntity.CheckPassword(req.Password) {
		return nil, ErrInvalidCredentials
	}

	// Check if email is verified
	if !userEntity.IsVerified {
		return &LoginResponse{User: authService.toUserDTO(userEntity)}, ErrEmailNotVerified
	}

	// Check if MFA is enabled
	if userEntity.MFAEnabled {
		if req.MFACode == "" {
			return &LoginResponse{MFARequired: true}, ErrMFARequired
		}

		// Validate MFA code
		valid, err := authService.otpSvc.ValidateTOTP(ctx, userEntity.MFASecret, req.MFACode)
		if err != nil || !valid {
			return nil, ErrInvalidCredentials
		}
	}

	// Generate tokens
	roles := authService.getUserRoles(userEntity)
	permissions := authService.getUserPermissions(userEntity)

	userType := computeUserType(roles)

	tenantID := ""
	if userEntity.TenantID != nil {
		tenantID = userEntity.TenantID.String()
	}

	accessToken, err := authService.tokenSvc.GenerateAccessToken(ctx, userEntity.ID, userEntity.Email, req.AppID, appEntity.AppName, roles, permissions, tenantID, userType)
	if err != nil {
		return nil, fmt.Errorf("failed to generate access token: %w", err)
	}

	refreshToken, err := authService.tokenSvc.GenerateRefreshToken(ctx, userEntity.ID, userEntity.Email, req.AppID, appEntity.AppName, roles, permissions, tenantID, userType)
	if err != nil {
		return nil, fmt.Errorf("failed to generate refresh token: %w", err)
	}

	// Create session
	newSession := &session.Session{
		UserID:       userEntity.ID,
		Token:        accessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    time.Now().Add(24 * time.Hour),
	}

	if err := authService.sessionRepo.Create(ctx, newSession); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	return &LoginResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		User:         authService.toUserDTO(userEntity),
		MFARequired:  false,
	}, nil
}

func (authService *Service) RefreshToken(ctx context.Context, refreshToken string) (string, string, error) {
	return authService.tokenSvc.RefreshAccessToken(ctx, refreshToken)
}

func (authService *Service) Logout(ctx context.Context, token string) error {
	return authService.sessionRepo.Revoke(ctx, token)
}

func (authService *Service) ValidateToken(ctx context.Context, token string) (*ports.TokenClaims, error) {
	return authService.tokenSvc.ValidateToken(ctx, token)
}

func (authService *Service) EnableMFA(ctx context.Context, userID uuid.UUID) (string, []byte, error) {
	userEntity, err := authService.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return "", nil, err
		}
		return "", nil, fmt.Errorf("failed to get user: %w", err)
	}

	// Generate secret
	secret, err := authService.otpSvc.GenerateSecret(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate secret: %w", err)
	}

	// Generate QR code
	qrCodeBytes, err := authService.otpSvc.GenerateQRCode(ctx, secret, userEntity.Email)
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate QR code: %w", err)
	}

	// Update user with secret but keep MFA disabled until verified
	userEntity.MFASecret = secret
	if err := authService.userRepo.Update(ctx, userEntity); err != nil {
		return "", nil, fmt.Errorf("failed to update user: %w", err)
	}

	return secret, qrCodeBytes, nil
}

func (authService *Service) VerifyMFA(ctx context.Context, userID uuid.UUID, code string) error {
	userEntity, err := authService.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return err
		}
		return fmt.Errorf("failed to get user: %w", err)
	}

	if userEntity.MFASecret == "" {
		return errors.New("MFA secret not found, please enable MFA first")
	}

	// Validate the MFA code
	valid, err := authService.otpSvc.ValidateTOTP(ctx, userEntity.MFASecret, code)
	if err != nil || !valid {
		return ErrInvalidMFACode
	}

	// Enable MFA after successful verification
	userEntity.MFAEnabled = true
	return authService.userRepo.Update(ctx, userEntity)
}

func (authService *Service) DisableMFA(ctx context.Context, userID uuid.UUID, code string) error {
	userEntity, err := authService.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return err
		}
		return fmt.Errorf("failed to get user: %w", err)
	}

	if !userEntity.MFAEnabled {
		return ErrMFANotEnabled
	}

	// Validate code before disabling
	valid, err := authService.otpSvc.ValidateTOTP(ctx, userEntity.MFASecret, code)
	if err != nil || !valid {
		return ErrInvalidMFACode
	}

	userEntity.MFAEnabled = false
	userEntity.MFASecret = ""
	return authService.userRepo.Update(ctx, userEntity)
}

// SendVerificationEmail emails a new verification code to an unverified user.
// The code is never returned: only the owner of the address may see it.
func (authService *Service) SendVerificationEmail(ctx context.Context, userID uuid.UUID, site ports.Site) error {
	userEntity, err := authService.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return err
		}
		return fmt.Errorf("failed to get user: %w", err)
	}

	if userEntity.IsVerified {
		return errors.New("user already verified")
	}
	if authService.overLimit(ctx, "verify-send:"+userID.String(), codeSendMax, codeSendWindow) {
		return ErrTooManyAttempts
	}

	code, err := authService.otpSvc.GenerateEmailOTP(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to generate OTP: %w", err)
	}
	if authService.mailer == nil {
		return ErrEmailNotSent
	}
	if err := authService.mailer.SendVerificationCode(ctx, site, userEntity.Email, userEntity.FirstName, userEntity.LastName, userID.String(), code); err != nil {
		authService.log().Error("verification email not sent", zap.String("user_id", userID.String()), zap.Error(err))
		return ErrEmailNotSent
	}
	return nil
}

// VerifyEmail validates the OTP code and marks the user as verified. The
// welcome email is in the look of site.
func (authService *Service) VerifyEmail(ctx context.Context, userID uuid.UUID, code string, site ports.Site) error {
	userEntity, err := authService.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return err
		}
		return fmt.Errorf("failed to get user: %w", err)
	}

	if userEntity.IsVerified {
		return errors.New("user already verified")
	}
	if authService.overLimit(ctx, "code-check:"+userID.String(), codeCheckMax, codeCheckWindow) {
		return ErrTooManyAttempts
	}

	// Validate the email OTP
	valid, err := authService.otpSvc.ValidateEmailOTP(ctx, userID, code)
	if err != nil {
		return fmt.Errorf("failed to validate OTP: %w", err)
	}

	if !valid {
		return ErrInvalidVerification
	}

	// Mark user as verified
	userEntity.IsVerified = true
	if err := authService.userRepo.Update(ctx, userEntity); err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	// The browser used to send this; it may no longer reach the email service.
	if authService.mailer != nil {
		if err := authService.mailer.SendWelcome(ctx, site, userEntity.Email, userEntity.FirstName, userEntity.LastName, userEntity.Username); err != nil {
			authService.log().Warn("welcome email not sent", zap.String("user_id", userID.String()), zap.Error(err))
		}
	}

	return nil
}

// ForgotPassword emails a password reset code if the address has an account.
// It answers the same either way, so it doesn't reveal who has an account, and
// it never returns the code.
func (authService *Service) ForgotPassword(ctx context.Context, email string, site ports.Site) error {
	address := strings.ToLower(strings.TrimSpace(email))
	if authService.overLimit(ctx, "reset-send:"+address, codeSendMax, codeSendWindow) {
		return ErrTooManyAttempts
	}

	userEntity, err := authService.userRepo.GetByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return nil
		}
		return fmt.Errorf("failed to get user: %w", err)
	}

	code, err := authService.otpSvc.GenerateEmailOTP(ctx, userEntity.ID)
	if err != nil {
		return fmt.Errorf("failed to generate OTP: %w", err)
	}
	if authService.mailer == nil {
		authService.log().Error("password reset email not sent: no mailer configured")
		return nil
	}
	if err := authService.mailer.SendPasswordResetCode(ctx, site, userEntity.Email, code); err != nil {
		// Logged, not returned: an error here would show the address has an account.
		authService.log().Error("password reset email not sent", zap.String("user_id", userEntity.ID.String()), zap.Error(err))
	}
	return nil
}

// ResetPassword validates the OTP code and resets the user's password
func (authService *Service) ResetPassword(ctx context.Context, email, code, newPassword string) error {
	userEntity, err := authService.userRepo.GetByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, ports.ErrUserNotFound) {
			return ErrInvalidVerification
		}
		return fmt.Errorf("failed to get user: %w", err)
	}
	if authService.overLimit(ctx, "code-check:"+userEntity.ID.String(), codeCheckMax, codeCheckWindow) {
		return ErrTooManyAttempts
	}

	// Validate the password reset OTP
	valid, err := authService.otpSvc.ValidateEmailOTP(ctx, userEntity.ID, code)
	if err != nil {
		return fmt.Errorf("failed to validate OTP: %w", err)
	}

	if !valid {
		return ErrInvalidVerification
	}

	// Set new password
	if err := userEntity.SetPassword(newPassword); err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	// The code arrived by email, so the address is proven too.
	userEntity.IsVerified = true

	// Update user with new password
	if err := authService.userRepo.Update(ctx, userEntity); err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	// Whoever knew the old password is signed out everywhere.
	if err := authService.sessionRepo.RevokeAllForUser(ctx, userEntity.ID); err != nil {
		authService.log().Error("sessions not revoked after password reset", zap.String("user_id", userEntity.ID.String()), zap.Error(err))
	}

	return nil
}

func (authService *Service) toUserDTO(userEntity *user.User) *UserDTO {
	tenantID := ""
	if userEntity.TenantID != nil {
		tenantID = userEntity.TenantID.String()
	}
	return &UserDTO{
		ID:         userEntity.ID,
		UserID:     userEntity.ID,
		Email:      userEntity.Email,
		Username:   userEntity.Username,
		FirstName:  userEntity.FirstName,
		LastName:   userEntity.LastName,
		IsVerified: userEntity.IsVerified,
		MFAEnabled: userEntity.MFAEnabled,
		UserType:   computeUserType(authService.getUserRoles(userEntity)),
		TenantID:   tenantID,
	}
}

// computeUserType derives the platform/customer distinction purely from
// role membership -- there's no stored column for it. Single source of
// truth for both Login's token claims and toUserDTO's API response,
// previously duplicated in both places.
func computeUserType(roleNames []string) string {
	for _, r := range roleNames {
		if r == "Super Admin" {
			return "super_admin"
		}
	}
	return "customer"
}

func (authService *Service) hasRole(userEntity *user.User, roleName string) bool {
	for _, assignedRole := range userEntity.Roles {
		if assignedRole.Name == roleName {
			return true
		}
	}
	return false
}

func (authService *Service) getUserRoles(userEntity *user.User) []string {
	roles := make([]string, len(userEntity.Roles))
	for roleIndex, assignedRole := range userEntity.Roles {
		roles[roleIndex] = assignedRole.Name
	}
	return roles
}

func (authService *Service) getUserPermissions(userEntity *user.User) []string {
	permissionSet := make(map[string]struct{})
	for _, assignedRole := range userEntity.Roles {
		for _, perm := range assignedRole.Permissions {
			key := fmt.Sprintf("%s:%s", perm.Resource, perm.Action)
			permissionSet[key] = struct{}{}
		}
	}
	permissions := make([]string, 0, len(permissionSet))
	for permission := range permissionSet {
		permissions = append(permissions, permission)
	}
	return permissions
}

func (authService *Service) ensureCustomerRole(ctx context.Context, userID uuid.UUID) error {
	roleEntity, err := authService.roleRepo.GetByName(ctx, "Customer")
	if err != nil {
		return ErrRoleAssignmentFailed
	}
	if err := authService.userRepo.AssignRole(ctx, userID, roleEntity.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
		return ErrRoleAssignmentFailed
	}
	return nil
}

func (authService *Service) ensureTenantAdminRole(ctx context.Context, userID uuid.UUID) error {
	roleEntity, err := authService.roleRepo.GetByName(ctx, "Tenant Admin")
	if err != nil {
		return ErrRoleAssignmentFailed
	}
	if err := authService.userRepo.AssignRole(ctx, userID, roleEntity.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
		return ErrRoleAssignmentFailed
	}
	return nil
}
