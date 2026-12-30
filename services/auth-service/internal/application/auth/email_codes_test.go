package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type sentEmail struct{ kind, to, code string }

type fakeMailer struct {
	sent []sentEmail
	err  error
}

func (f *fakeMailer) SendVerificationCode(_ context.Context, to, _, _, code string) error {
	f.sent = append(f.sent, sentEmail{"verify", to, code})
	return f.err
}

func (f *fakeMailer) SendPasswordResetCode(_ context.Context, to, code string) error {
	f.sent = append(f.sent, sentEmail{"reset", to, code})
	return f.err
}

type codeRig struct {
	users    *MockUserRepository
	sessions *MockSessionRepository
	otp      *MockOTPService
	cache    *MockCacheService
	mailer   *fakeMailer
	service  *auth.Service
}

// attempts is what the rate-limit counter returns for every key.
func newCodeRig(attempts int64) *codeRig {
	rig := &codeRig{
		users:    new(MockUserRepository),
		sessions: new(MockSessionRepository),
		otp:      new(MockOTPService),
		cache:    new(MockCacheService),
		mailer:   &fakeMailer{},
	}
	rig.cache.On("IncrementWithExpiry", mock.Anything, mock.Anything, mock.Anything).Return(attempts, nil)
	rig.service = auth.NewService(rig.users, rig.sessions, new(MockTokenService), rig.otp, rig.cache,
		new(MockRoleRepository), new(MockAppRepository), new(MockCloudSpaceRepository), new(MockTenantRepository)).
		WithMailer(rig.mailer, zap.NewNop())
	return rig
}

func TestForgotPasswordEmailsTheCodeAndReturnsNothing(t *testing.T) {
	rig := newCodeRig(1)
	owner := &user.User{ID: uuid.New(), Email: "ada@example.com"}
	rig.users.On("GetByEmail", mock.Anything, "ada@example.com").Return(owner, nil)
	rig.otp.On("GenerateEmailOTP", mock.Anything, owner.ID).Return("482913", nil)

	require.NoError(t, rig.service.ForgotPassword(context.Background(), "ada@example.com"))
	assert.Equal(t, []sentEmail{{"reset", "ada@example.com", "482913"}}, rig.mailer.sent)
}

func TestForgotPasswordLooksTheSameForUnknownAddressesAndMailFailures(t *testing.T) {
	rig := newCodeRig(1)
	rig.users.On("GetByEmail", mock.Anything, "nobody@example.com").Return(nil, ports.ErrUserNotFound)
	require.NoError(t, rig.service.ForgotPassword(context.Background(), "nobody@example.com"))
	assert.Empty(t, rig.mailer.sent)

	rig = newCodeRig(1)
	rig.mailer.err = errors.New("mail server down")
	owner := &user.User{ID: uuid.New(), Email: "ada@example.com"}
	rig.users.On("GetByEmail", mock.Anything, "ada@example.com").Return(owner, nil)
	rig.otp.On("GenerateEmailOTP", mock.Anything, owner.ID).Return("482913", nil)
	require.NoError(t, rig.service.ForgotPassword(context.Background(), "ada@example.com"))
}

func TestForgotPasswordIsRateLimitedBeforeLookingUpTheAddress(t *testing.T) {
	rig := newCodeRig(6)
	err := rig.service.ForgotPassword(context.Background(), "ada@example.com")
	assert.ErrorIs(t, err, auth.ErrTooManyAttempts)
	rig.users.AssertNotCalled(t, "GetByEmail", mock.Anything, mock.Anything)
}

func TestResetPasswordStopsGuessing(t *testing.T) {
	rig := newCodeRig(11)
	owner := &user.User{ID: uuid.New(), Email: "ada@example.com"}
	rig.users.On("GetByEmail", mock.Anything, "ada@example.com").Return(owner, nil)

	err := rig.service.ResetPassword(context.Background(), "ada@example.com", "000000", "new-password-1")
	assert.ErrorIs(t, err, auth.ErrTooManyAttempts)
	rig.otp.AssertNotCalled(t, "ValidateEmailOTP", mock.Anything, mock.Anything, mock.Anything)
}

func TestResetPasswordVerifiesTheAddressAndSignsOutEverywhere(t *testing.T) {
	rig := newCodeRig(1)
	owner := &user.User{ID: uuid.New(), Email: "ada@example.com"}
	rig.users.On("GetByEmail", mock.Anything, "ada@example.com").Return(owner, nil)
	rig.otp.On("ValidateEmailOTP", mock.Anything, owner.ID, "482913").Return(true, nil)
	rig.users.On("Update", mock.Anything, mock.AnythingOfType("*user.User")).Return(nil)
	rig.sessions.On("RevokeAllForUser", mock.Anything, owner.ID).Return(nil)

	require.NoError(t, rig.service.ResetPassword(context.Background(), "ada@example.com", "482913", "new-password-1"))
	assert.True(t, owner.IsVerified)
	rig.sessions.AssertExpectations(t)
}

func TestSendVerificationEmail(t *testing.T) {
	rig := newCodeRig(1)
	pending := &user.User{ID: uuid.New(), Email: "new@example.com", FirstName: "New"}
	rig.users.On("GetByID", mock.Anything, pending.ID).Return(pending, nil)
	rig.otp.On("GenerateEmailOTP", mock.Anything, pending.ID).Return("111222", nil)

	require.NoError(t, rig.service.SendVerificationEmail(context.Background(), pending.ID))
	assert.Equal(t, []sentEmail{{"verify", "new@example.com", "111222"}}, rig.mailer.sent)

	rig.mailer.err = errors.New("mail server down")
	assert.ErrorIs(t, rig.service.SendVerificationEmail(context.Background(), pending.ID), auth.ErrEmailNotSent)

	limited := newCodeRig(6)
	limited.users.On("GetByID", mock.Anything, pending.ID).Return(pending, nil)
	assert.ErrorIs(t, limited.service.SendVerificationEmail(context.Background(), pending.ID), auth.ErrTooManyAttempts)
}

func TestVerifyEmailStopsGuessing(t *testing.T) {
	rig := newCodeRig(11)
	pending := &user.User{ID: uuid.New(), Email: "new@example.com"}
	rig.users.On("GetByID", mock.Anything, pending.ID).Return(pending, nil)
	assert.ErrorIs(t, rig.service.VerifyEmail(context.Background(), pending.ID, "000000"), auth.ErrTooManyAttempts)
}
