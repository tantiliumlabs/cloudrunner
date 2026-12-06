package auth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/session"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

type MockUserRepository struct {
	mock.Mock
}

func (mockUserRepo *MockUserRepository) Create(ctx context.Context, userToCreate *user.User) (*user.User, error) {
	args := mockUserRepo.Called(ctx, userToCreate)
	firstReturnValue := args.Get(0)
	switch typed := firstReturnValue.(type) {
	case func(context.Context, *user.User) *user.User:
		return typed(ctx, userToCreate), args.Error(1)
	case *user.User:
		return typed, args.Error(1)
	case nil:
		return nil, args.Error(1)
	default:
		return nil, errors.New("unexpected Create return type")
	}
}

func (mockUserRepo *MockUserRepository) GetByEmail(ctx context.Context, email string) (*user.User, error) {
	args := mockUserRepo.Called(ctx, email)
	if userReturnValue := args.Get(0); userReturnValue != nil {
		return userReturnValue.(*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockUserRepo *MockUserRepository) GetByID(ctx context.Context, id uuid.UUID) (*user.User, error) {
	args := mockUserRepo.Called(ctx, id)
	if userReturnValue := args.Get(0); userReturnValue != nil {
		return userReturnValue.(*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockUserRepo *MockUserRepository) GetByUsername(ctx context.Context, username string) (*user.User, error) {
	args := mockUserRepo.Called(ctx, username)
	if userReturnValue := args.Get(0); userReturnValue != nil {
		return userReturnValue.(*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockUserRepo *MockUserRepository) Update(ctx context.Context, userEntity *user.User) error {
	args := mockUserRepo.Called(ctx, userEntity)
	return args.Error(0)
}

func (mockUserRepo *MockUserRepository) Delete(ctx context.Context, id uuid.UUID) error {
	args := mockUserRepo.Called(ctx, id)
	return args.Error(0)
}

func (mockUserRepo *MockUserRepository) List(ctx context.Context, limit, offset int) ([]*user.User, error) {
	args := mockUserRepo.Called(ctx, limit, offset)
	if users := args.Get(0); users != nil {
		return users.([]*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockUserRepo *MockUserRepository) CountByTenant(ctx context.Context, tenantID uuid.UUID) (int, error) {
	args := mockUserRepo.Called(ctx, tenantID)
	return args.Int(0), args.Error(1)
}

func (mockUserRepo *MockUserRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*user.User, error) {
	args := mockUserRepo.Called(ctx, tenantID, limit, offset)
	if users := args.Get(0); users != nil {
		return users.([]*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockUserRepo *MockUserRepository) AssignRole(ctx context.Context, userID, roleID uuid.UUID) error {
	args := mockUserRepo.Called(ctx, userID, roleID)
	return args.Error(0)
}

func (mockUserRepo *MockUserRepository) RemoveRole(ctx context.Context, userID, roleID uuid.UUID) error {
	args := mockUserRepo.Called(ctx, userID, roleID)
	return args.Error(0)
}

type MockSessionRepository struct {
	mock.Mock
}

func (mockSessionRepo *MockSessionRepository) Create(ctx context.Context, sessionEntity *session.Session) error {
	args := mockSessionRepo.Called(ctx, sessionEntity)
	return args.Error(0)
}

func (mockSessionRepo *MockSessionRepository) GetByToken(ctx context.Context, token string) (*session.Session, error) {
	args := mockSessionRepo.Called(ctx, token)
	if sessionReturnValue := args.Get(0); sessionReturnValue != nil {
		return sessionReturnValue.(*session.Session), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockSessionRepo *MockSessionRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*session.Session, error) {
	args := mockSessionRepo.Called(ctx, userID)
	if sessions := args.Get(0); sessions != nil {
		return sessions.([]*session.Session), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockSessionRepo *MockSessionRepository) Update(ctx context.Context, sessionEntity *session.Session) error {
	args := mockSessionRepo.Called(ctx, sessionEntity)
	return args.Error(0)
}

func (mockSessionRepo *MockSessionRepository) Revoke(ctx context.Context, token string) error {
	args := mockSessionRepo.Called(ctx, token)
	return args.Error(0)
}

func (mockSessionRepo *MockSessionRepository) RevokeAllForUser(ctx context.Context, userID uuid.UUID) error {
	args := mockSessionRepo.Called(ctx, userID)
	return args.Error(0)
}

func (mockSessionRepo *MockSessionRepository) DeleteExpired(ctx context.Context) error {
	args := mockSessionRepo.Called(ctx)
	return args.Error(0)
}

type MockOTPService struct {
	mock.Mock
}

func (mockOTPService *MockOTPService) GenerateTOTP(ctx context.Context, secret string) (string, error) {
	args := mockOTPService.Called(ctx, secret)
	return args.String(0), args.Error(1)
}

func (mockOTPService *MockOTPService) ValidateTOTP(ctx context.Context, secret, code string) (bool, error) {
	args := mockOTPService.Called(ctx, secret, code)
	return args.Bool(0), args.Error(1)
}

func (mockOTPService *MockOTPService) GenerateSecret(ctx context.Context) (string, error) {
	args := mockOTPService.Called(ctx)
	return args.String(0), args.Error(1)
}

func (mockOTPService *MockOTPService) GenerateEmailOTP(ctx context.Context, userID uuid.UUID) (string, error) {
	args := mockOTPService.Called(ctx, userID)
	return args.String(0), args.Error(1)
}

func (mockOTPService *MockOTPService) ValidateEmailOTP(ctx context.Context, userID uuid.UUID, code string) (bool, error) {
	args := mockOTPService.Called(ctx, userID, code)
	return args.Bool(0), args.Error(1)
}

func (mockOTPService *MockOTPService) GenerateQRCode(ctx context.Context, secret, email string) ([]byte, error) {
	args := mockOTPService.Called(ctx, secret, email)
	if qr := args.Get(0); qr != nil {
		return qr.([]byte), args.Error(1)
	}
	return nil, args.Error(1)
}

type MockCacheService struct {
	mock.Mock
}

func (mockCacheService *MockCacheService) Set(ctx context.Context, key string, value interface{}, ttl int) error {
	args := mockCacheService.Called(ctx, key, value, ttl)
	return args.Error(0)
}

func (mockCacheService *MockCacheService) Get(ctx context.Context, key string, dest interface{}) error {
	args := mockCacheService.Called(ctx, key, dest)
	return args.Error(0)
}

func (mockCacheService *MockCacheService) Delete(ctx context.Context, key string) error {
	args := mockCacheService.Called(ctx, key)
	return args.Error(0)
}

func (mockCacheService *MockCacheService) Exists(ctx context.Context, key string) (bool, error) {
	args := mockCacheService.Called(ctx, key)
	return args.Bool(0), args.Error(1)
}

func (mockCacheService *MockCacheService) IncrementWithExpiry(ctx context.Context, key string, ttl int) (int64, error) {
	args := mockCacheService.Called(ctx, key, ttl)
	return args.Get(0).(int64), args.Error(1)
}

type MockTokenService struct {
	mock.Mock
}

func (mockTokenService *MockTokenService) GenerateAccessToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error) {
	args := mockTokenService.Called(ctx, userID, email, appID, appName, roles, permissions, tenantID, userType)
	return args.String(0), args.Error(1)
}

func (mockTokenService *MockTokenService) GenerateRefreshToken(ctx context.Context, userID uuid.UUID, email string, appID uuid.UUID, appName string, roles []string, permissions []string, tenantID string, userType string) (string, error) {
	args := mockTokenService.Called(ctx, userID, email, appID, appName, roles, permissions, tenantID, userType)
	return args.String(0), args.Error(1)
}

func (mockTokenService *MockTokenService) ValidateToken(ctx context.Context, token string) (*ports.TokenClaims, error) {
	args := mockTokenService.Called(ctx, token)
	if claims := args.Get(0); claims != nil {
		return claims.(*ports.TokenClaims), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockTokenService *MockTokenService) RefreshAccessToken(ctx context.Context, refreshToken string) (string, string, error) {
	args := mockTokenService.Called(ctx, refreshToken)
	return args.String(0), args.String(1), args.Error(2)
}

type MockRoleRepository struct {
	mock.Mock
}

func (mockRoleRepo *MockRoleRepository) Create(ctx context.Context, role *role.Role) error {
	args := mockRoleRepo.Called(ctx, role)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) GetByID(ctx context.Context, id uuid.UUID) (*role.Role, error) {
	args := mockRoleRepo.Called(ctx, id)
	if roleReturnValue := args.Get(0); roleReturnValue != nil {
		return roleReturnValue.(*role.Role), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockRoleRepo *MockRoleRepository) GetByName(ctx context.Context, name string) (*role.Role, error) {
	args := mockRoleRepo.Called(ctx, name)
	if roleReturnValue := args.Get(0); roleReturnValue != nil {
		return roleReturnValue.(*role.Role), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockRoleRepo *MockRoleRepository) Update(ctx context.Context, role *role.Role) error {
	args := mockRoleRepo.Called(ctx, role)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) Delete(ctx context.Context, id uuid.UUID) error {
	args := mockRoleRepo.Called(ctx, id)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) List(ctx context.Context) ([]*role.Role, error) {
	args := mockRoleRepo.Called(ctx)
	if roles := args.Get(0); roles != nil {
		return roles.([]*role.Role), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockRoleRepo *MockRoleRepository) AddPermission(ctx context.Context, roleID uuid.UUID, perm *role.Permission) error {
	args := mockRoleRepo.Called(ctx, roleID, perm)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) RemovePermission(ctx context.Context, permissionID uuid.UUID) error {
	args := mockRoleRepo.Called(ctx, permissionID)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) ReplacePermissions(ctx context.Context, roleID uuid.UUID, perms []role.Permission) error {
	args := mockRoleRepo.Called(ctx, roleID, perms)
	return args.Error(0)
}

func (mockRoleRepo *MockRoleRepository) ListUsers(ctx context.Context, roleID uuid.UUID, limit, offset int) ([]*user.User, error) {
	args := mockRoleRepo.Called(ctx, roleID, limit, offset)
	if users := args.Get(0); users != nil {
		return users.([]*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

type MockAppRepository struct {
	mock.Mock
}

func (mockAppRepo *MockAppRepository) Create(ctx context.Context, appObj *app.App) error {
	args := mockAppRepo.Called(ctx, appObj)
	return args.Error(0)
}

func (mockAppRepo *MockAppRepository) GetByID(ctx context.Context, id uuid.UUID) (*app.App, error) {
	args := mockAppRepo.Called(ctx, id)
	if appReturnValue := args.Get(0); appReturnValue != nil {
		return appReturnValue.(*app.App), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockAppRepo *MockAppRepository) List(ctx context.Context, limit, offset int) ([]*app.App, error) {
	args := mockAppRepo.Called(ctx, limit, offset)
	if apps := args.Get(0); apps != nil {
		return apps.([]*app.App), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockAppRepo *MockAppRepository) ListByCloudSpace(ctx context.Context, spaceID uuid.UUID, limit, offset int) ([]*app.App, error) {
	args := mockAppRepo.Called(ctx, spaceID, limit, offset)
	if apps := args.Get(0); apps != nil {
		return apps.([]*app.App), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockAppRepo *MockAppRepository) Update(ctx context.Context, appObj *app.App) error {
	args := mockAppRepo.Called(ctx, appObj)
	return args.Error(0)
}

func (mockAppRepo *MockAppRepository) Delete(ctx context.Context, id uuid.UUID) error {
	args := mockAppRepo.Called(ctx, id)
	return args.Error(0)
}

func (mockAppRepo *MockAppRepository) AssignUser(ctx context.Context, appID, userID uuid.UUID) error {
	args := mockAppRepo.Called(ctx, appID, userID)
	return args.Error(0)
}

func (mockAppRepo *MockAppRepository) RemoveUser(ctx context.Context, appID, userID uuid.UUID) error {
	args := mockAppRepo.Called(ctx, appID, userID)
	return args.Error(0)
}

func (mockAppRepo *MockAppRepository) IsUserAssigned(ctx context.Context, appID, userID uuid.UUID) (bool, error) {
	args := mockAppRepo.Called(ctx, appID, userID)
	return args.Bool(0), args.Error(1)
}

func (mockAppRepo *MockAppRepository) ListUsers(ctx context.Context, appID uuid.UUID, limit, offset int) ([]*user.User, error) {
	args := mockAppRepo.Called(ctx, appID, limit, offset)
	if users := args.Get(0); users != nil {
		return users.([]*user.User), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockAppRepo *MockAppRepository) ListAppsForUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*app.App, error) {
	args := mockAppRepo.Called(ctx, userID, limit, offset)
	if apps := args.Get(0); apps != nil {
		return apps.([]*app.App), args.Error(1)
	}
	return nil, args.Error(1)
}

type MockCloudSpaceRepository struct {
	mock.Mock
}

func (mockCloudRepo *MockCloudSpaceRepository) Create(ctx context.Context, space *cloudspace.CloudSpace) error {
	args := mockCloudRepo.Called(ctx, space)
	return args.Error(0)
}

func (mockCloudRepo *MockCloudSpaceRepository) GetByID(ctx context.Context, id uuid.UUID) (*cloudspace.CloudSpace, error) {
	args := mockCloudRepo.Called(ctx, id)
	if space := args.Get(0); space != nil {
		return space.(*cloudspace.CloudSpace), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockCloudRepo *MockCloudSpaceRepository) ListByTenantID(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	args := mockCloudRepo.Called(ctx, tenantID, limit, offset)
	if spaces := args.Get(0); spaces != nil {
		return spaces.([]*cloudspace.CloudSpace), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockCloudRepo *MockCloudSpaceRepository) CountByTenantID(ctx context.Context, tenantID uuid.UUID) (int, error) {
	args := mockCloudRepo.Called(ctx, tenantID)
	return args.Int(0), args.Error(1)
}

func (mockCloudRepo *MockCloudSpaceRepository) SetDefault(ctx context.Context, cloudSpaceID, tenantID uuid.UUID) error {
	args := mockCloudRepo.Called(ctx, cloudSpaceID, tenantID)
	return args.Error(0)
}

func (mockCloudRepo *MockCloudSpaceRepository) GetDefaultForTenant(ctx context.Context, tenantID uuid.UUID) (*cloudspace.CloudSpace, error) {
	args := mockCloudRepo.Called(ctx, tenantID)
	if space := args.Get(0); space != nil {
		return space.(*cloudspace.CloudSpace), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockCloudRepo *MockCloudSpaceRepository) List(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	args := mockCloudRepo.Called(ctx, limit, offset)
	if spaces := args.Get(0); spaces != nil {
		return spaces.([]*cloudspace.CloudSpace), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockCloudRepo *MockCloudSpaceRepository) ListWithBudget(ctx context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	return nil, nil
}

func (mockCloudRepo *MockCloudSpaceRepository) Update(ctx context.Context, space *cloudspace.CloudSpace) error {
	args := mockCloudRepo.Called(ctx, space)
	return args.Error(0)
}

func (mockCloudRepo *MockCloudSpaceRepository) Delete(ctx context.Context, id uuid.UUID) error {
	args := mockCloudRepo.Called(ctx, id)
	return args.Error(0)
}

type MockTenantRepository struct {
	mock.Mock
}

func (mockTenantRepo *MockTenantRepository) Create(ctx context.Context, t *tenant.Tenant) error {
	args := mockTenantRepo.Called(ctx, t)
	return args.Error(0)
}

func (mockTenantRepo *MockTenantRepository) GetByID(ctx context.Context, id uuid.UUID) (*tenant.Tenant, error) {
	args := mockTenantRepo.Called(ctx, id)
	if t := args.Get(0); t != nil {
		return t.(*tenant.Tenant), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockTenantRepo *MockTenantRepository) List(ctx context.Context, limit, offset int) ([]*tenant.Tenant, error) {
	args := mockTenantRepo.Called(ctx, limit, offset)
	if tenants := args.Get(0); tenants != nil {
		return tenants.([]*tenant.Tenant), args.Error(1)
	}
	return nil, args.Error(1)
}

func (mockTenantRepo *MockTenantRepository) Update(ctx context.Context, t *tenant.Tenant) error {
	args := mockTenantRepo.Called(ctx, t)
	return args.Error(0)
}

func (mockTenantRepo *MockTenantRepository) Delete(ctx context.Context, id uuid.UUID) error {
	args := mockTenantRepo.Called(ctx, id)
	return args.Error(0)
}

func TestAuthService_Register(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(1), nil)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	appID := uuid.New()
	roleID := uuid.New()
	tenantAdminRoleID := uuid.New()

	// Mock expectations
	appRepo.On("GetByID", mock.Anything, appID).Return(&app.App{ID: appID, AppName: "Test App"}, nil)
	userRepo.On("GetByEmail", mock.Anything, "test@example.com").Return(nil, errors.New("not found"))
	tenantRepo.On("Create", mock.Anything, mock.AnythingOfType("*tenant.Tenant")).Return(nil)
	userRepo.On("Create", mock.Anything, mock.AnythingOfType("*user.User")).Return(
		func(_ context.Context, createdUser *user.User) *user.User {
			createdUser.ID = uuid.New()
			return createdUser
		},
		nil,
	)
	roleRepo.On("GetByName", mock.Anything, "Customer").Return(&role.Role{ID: roleID, Name: "Customer"}, nil)
	roleRepo.On("GetByName", mock.Anything, "Tenant Admin").Return(&role.Role{ID: tenantAdminRoleID, Name: "Tenant Admin"}, nil)
	userRepo.On("AssignRole", mock.Anything, mock.Anything, roleID).Return(nil)
	userRepo.On("AssignRole", mock.Anything, mock.Anything, tenantAdminRoleID).Return(nil)
	appRepo.On("AssignUser", mock.Anything, appID, mock.Anything).Return(nil)

	req := auth.RegisterRequest{
		Email:    "test@example.com",
		Username: "testuser",
		Password: "password123",
		AppID:    appID,
	}

	user, err := service.Register(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "test@example.com", user.Email)

	userRepo.AssertExpectations(t)
}

func TestAuthService_BootstrapSuperAdmin_CreatesNewUser(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	roleID := uuid.New()
	userRepo.On("GetByEmail", mock.Anything, "admin@example.com").Return(nil, errors.New("not found"))
	// No tenantRepo.Create expectation set -- BootstrapSuperAdmin must
	// never create a Tenant (a platform-wide Super Admin has none), unlike
	// Register. Asserting no unexpected call happened via AssertExpectations
	// below (tenantRepo has zero .On() calls registered, so any call would
	// fail the mock).
	userRepo.On("Create", mock.Anything, mock.AnythingOfType("*user.User")).Return(
		func(_ context.Context, createdUser *user.User) *user.User {
			createdUser.ID = uuid.New()
			return createdUser
		},
		nil,
	)
	roleRepo.On("GetByName", mock.Anything, "Super Admin").Return(&role.Role{ID: roleID, Name: "Super Admin"}, nil)
	userRepo.On("AssignRole", mock.Anything, mock.Anything, roleID).Return(nil)

	result, err := service.BootstrapSuperAdmin(context.Background(), auth.BootstrapSuperAdminRequest{
		Email:    "admin@example.com",
		Username: "admin",
		Password: "a-real-password",
	})
	require.NoError(t, err)
	assert.Equal(t, "admin@example.com", result.Email)

	userRepo.AssertExpectations(t)
	tenantRepo.AssertExpectations(t)
	tenantRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

func TestAuthService_BootstrapSuperAdmin_UpdatesExistingUser(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	existingID := uuid.New()
	roleID := uuid.New()
	userRepo.On("GetByEmail", mock.Anything, "admin@example.com").Return(
		&user.User{ID: existingID, Email: "admin@example.com", Username: "old-name"}, nil,
	)
	userRepo.On("Update", mock.Anything, mock.MatchedBy(func(u *user.User) bool {
		return u.ID == existingID && u.Username == "admin" && u.PasswordHash != ""
	})).Return(nil)
	roleRepo.On("GetByName", mock.Anything, "Super Admin").Return(&role.Role{ID: roleID, Name: "Super Admin"}, nil)
	userRepo.On("AssignRole", mock.Anything, existingID, roleID).Return(nil)

	// Calling this a second time (a lost-password reset, or a re-run of
	// the chart's post-install hook against an already-bootstrapped
	// install) must update the existing account in place, never create a
	// second one -- confirmed here by NOT registering a "Create" mock
	// expectation at all; a call to it would fail the mock.
	result, err := service.BootstrapSuperAdmin(context.Background(), auth.BootstrapSuperAdminRequest{
		Email:    "admin@example.com",
		Username: "admin",
		Password: "a-new-password",
	})
	require.NoError(t, err)
	assert.Equal(t, existingID, result.ID)

	userRepo.AssertExpectations(t)
	userRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

func TestAuthService_Login_Success(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(1), nil)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	appID := uuid.New()

	userEntity := &user.User{
		Email:    "test@example.com",
		Username: "testuser",
	}
	userEntity.IsVerified = true
	require.NoError(t, userEntity.SetPassword("password123"))

	userRepo.On("GetByEmail", mock.Anything, "test@example.com").Return(userEntity, nil)
	appRepo.On("GetByID", mock.Anything, appID).Return(&app.App{ID: appID, AppName: "Test App"}, nil)
	appRepo.On("IsUserAssigned", mock.Anything, appID, mock.Anything).Return(true, nil)
	tokenService.On("GenerateAccessToken", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("access-token", nil)
	tokenService.On("GenerateRefreshToken", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("refresh-token", nil)
	sessionRepo.On("Create", mock.Anything, mock.AnythingOfType("*session.Session")).Return(nil)

	req := auth.LoginRequest{
		Email:    "test@example.com",
		Password: "password123",
		AppID:    appID,
	}

	response, err := service.Login(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "access-token", response.AccessToken)
	assert.Equal(t, "refresh-token", response.RefreshToken)
	assert.False(t, response.MFARequired)

	userRepo.AssertExpectations(t)
	tokenService.AssertExpectations(t)
	sessionRepo.AssertExpectations(t)
}

func TestAuthService_Login_SuperAdminBypassesAppAssignment(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(1), nil)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	appID := uuid.New()

	userEntity := &user.User{
		Email:    "superadmin@example.com",
		Username: "superadmin",
		Roles:    []role.Role{{Name: "Super Admin"}},
	}
	userEntity.IsVerified = true
	require.NoError(t, userEntity.SetPassword("password123"))

	userRepo.On("GetByEmail", mock.Anything, "superadmin@example.com").Return(userEntity, nil)
	appRepo.On("GetByID", mock.Anything, appID).Return(&app.App{ID: appID, AppName: "Some App The Super Admin Was Never Assigned To"}, nil)
	tokenService.On("GenerateAccessToken", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("access-token", nil)
	tokenService.On("GenerateRefreshToken", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("refresh-token", nil)
	sessionRepo.On("Create", mock.Anything, mock.AnythingOfType("*session.Session")).Return(nil)

	req := auth.LoginRequest{
		Email:    "superadmin@example.com",
		Password: "password123",
		AppID:    appID,
	}

	response, err := service.Login(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "access-token", response.AccessToken)

	// IsUserAssigned must never be called for a Super Admin -- asserting zero
	// calls (rather than mocking a return value) is what proves the app
	// membership check was skipped, not merely satisfied.
	appRepo.AssertNotCalled(t, "IsUserAssigned", mock.Anything, mock.Anything, mock.Anything)
	userRepo.AssertExpectations(t)
}

func TestAuthService_Login_RateLimited(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	// Simulate this email having already made more than the allowed number
	// of attempts within the window. No other mock is configured, so if
	// Login doesn't short-circuit on the rate limit, the test panics on an
	// unexpected call rather than silently passing.
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(11), nil)

	req := auth.LoginRequest{
		Email:    "attacker@example.com",
		Password: "guess-1234",
		AppID:    uuid.New(),
	}

	_, err := service.Login(context.Background(), req)
	assert.Equal(t, auth.ErrTooManyAttempts, err)
}

func TestAuthService_Register_RateLimited(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(6), nil)

	req := auth.RegisterRequest{
		Email:    "spammer@example.com",
		Username: "spammer",
		Password: "password123",
		AppID:    uuid.New(),
	}

	_, err := service.Register(context.Background(), req)
	assert.Equal(t, auth.ErrTooManyAttempts, err)
}

func TestAuthService_Login_InvalidPassword(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(1), nil)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	appID := uuid.New()

	userEntity := &user.User{
		Email:    "test@example.com",
		Username: "testuser",
	}
	require.NoError(t, userEntity.SetPassword("password123"))

	userRepo.On("GetByEmail", mock.Anything, "test@example.com").Return(userEntity, nil)
	appRepo.On("GetByID", mock.Anything, appID).Return(&app.App{ID: appID, AppName: "Test App"}, nil)
	appRepo.On("IsUserAssigned", mock.Anything, appID, mock.Anything).Return(true, nil)

	req := auth.LoginRequest{
		Email:    "test@example.com",
		Password: "wrong-password",
		AppID:    appID,
	}

	_, err := service.Login(context.Background(), req)
	assert.Error(t, err)
	assert.Equal(t, auth.ErrInvalidCredentials, err)
}

func TestAuthService_Login_EmailNotVerified(t *testing.T) {
	userRepo := new(MockUserRepository)
	sessionRepo := new(MockSessionRepository)
	tokenService := new(MockTokenService)
	otpService := new(MockOTPService)
	cacheService := new(MockCacheService)
	cacheService.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(int64(1), nil)
	roleRepo := new(MockRoleRepository)
	appRepo := new(MockAppRepository)
	cloudRepo := new(MockCloudSpaceRepository)
	tenantRepo := new(MockTenantRepository)

	service := auth.NewService(userRepo, sessionRepo, tokenService, otpService, cacheService, roleRepo, appRepo, cloudRepo, tenantRepo)

	appID := uuid.New()
	userID := uuid.New()

	userEntity := &user.User{
		ID:       userID,
		Email:    "test@example.com",
		Username: "testuser",
	}
	userEntity.IsVerified = false
	require.NoError(t, userEntity.SetPassword("password123"))

	userRepo.On("GetByEmail", mock.Anything, "test@example.com").Return(userEntity, nil)
	appRepo.On("GetByID", mock.Anything, appID).Return(&app.App{ID: appID, AppName: "Test App"}, nil)
	appRepo.On("IsUserAssigned", mock.Anything, appID, mock.Anything).Return(true, nil)

	req := auth.LoginRequest{
		Email:    "test@example.com",
		Password: "password123",
		AppID:    appID,
	}

	response, err := service.Login(context.Background(), req)
	assert.Error(t, err)
	assert.Equal(t, auth.ErrEmailNotVerified, err)
	require.NotNil(t, response)
	require.NotNil(t, response.User)
	assert.Equal(t, userID, response.User.ID)
	assert.Equal(t, "test@example.com", response.User.Email)

	userRepo.AssertExpectations(t)
	appRepo.AssertExpectations(t)
}

func TestRegisterRequest_UnmarshalJSON_AcceptsSnakeCaseAndCamelCase(t *testing.T) {
	testAppID := uuid.New()

	testCases := []struct {
		name    string
		payload string
	}{
		{
			name: "snake_case",
			payload: `{
				"email":"test@example.com",
				"username":"testuser",
				"password":"password123",
				"first_name":"Test",
				"last_name":"User",
				"app_id":"` + testAppID.String() + `"
			}`,
		},
		{
			name: "camelCase",
			payload: `{
				"email":"test@example.com",
				"username":"testuser",
				"password":"password123",
				"firstName":"Test",
				"lastName":"User",
				"appId":"` + testAppID.String() + `"
			}`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var request auth.RegisterRequest
			require.NoError(t, json.Unmarshal([]byte(testCase.payload), &request))

			assert.Equal(t, "test@example.com", request.Email)
			assert.Equal(t, "testuser", request.Username)
			assert.Equal(t, "password123", request.Password)
			assert.Equal(t, "Test", request.FirstName)
			assert.Equal(t, "User", request.LastName)
			assert.Equal(t, testAppID, request.AppID)
		})
	}
}

func TestLoginRequest_UnmarshalJSON_AcceptsSnakeCaseAndCamelCase(t *testing.T) {
	testAppID := uuid.New()

	testCases := []struct {
		name    string
		payload string
	}{
		{
			name: "snake_case",
			payload: `{
				"email":"test@example.com",
				"password":"password123",
				"mfa_code":"123456",
				"app_id":"` + testAppID.String() + `"
			}`,
		},
		{
			name: "camelCase",
			payload: `{
				"email":"test@example.com",
				"password":"password123",
				"mfaCode":"123456",
				"appId":"` + testAppID.String() + `"
			}`,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var request auth.LoginRequest
			require.NoError(t, json.Unmarshal([]byte(testCase.payload), &request))

			assert.Equal(t, "test@example.com", request.Email)
			assert.Equal(t, "password123", request.Password)
			assert.Equal(t, "123456", request.MFACode)
			assert.Equal(t, testAppID, request.AppID)
		})
	}
}

// Helper functions for tests (used by integration tests or other packages).
//
//nolint:unused
func setupTestDB(t *testing.T) *bun.DB {
	// Setup test database connection
	// Use docker container or test database
	sqldb := sql.OpenDB(pgdriver.NewConnector(
		pgdriver.WithDSN("postgres://test:test@localhost:5432/testdb?sslmode=disable"),
	))
	db := bun.NewDB(sqldb, pgdialect.New())

	// Run migrations
	// ...

	return db
}

//nolint:unused
func teardownTestDB(t *testing.T, db *bun.DB) {
	db.Close()
}
