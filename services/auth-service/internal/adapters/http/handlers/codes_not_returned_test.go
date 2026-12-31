package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

const oneTimeCode = "482913"

type oneUser struct {
	ports.UserRepository
	user *user.User
}

func (r oneUser) GetByEmail(context.Context, string) (*user.User, error) { return r.user, nil }
func (r oneUser) GetByID(context.Context, uuid.UUID) (*user.User, error) { return r.user, nil }

type fixedCode struct{ ports.OTPService }

func (fixedCode) GenerateEmailOTP(context.Context, uuid.UUID) (string, error) {
	return oneTimeCode, nil
}

type noLimits struct{ ports.CacheService }

func (noLimits) IncrementWithExpiry(context.Context, string, int) (int64, error) { return 1, nil }

type mailbox struct{ codes []string }

func (m *mailbox) SendVerificationCode(_ context.Context, _ ports.Site, _, _, _, _, code string) error {
	m.codes = append(m.codes, code)
	return nil
}

func (m *mailbox) SendPasswordResetCode(_ context.Context, _ ports.Site, _, code string) error {
	m.codes = append(m.codes, code)
	return nil
}

func (m *mailbox) SendWelcome(context.Context, ports.Site, string, string, string, string) error {
	return nil
}

// A code in a response would let anyone who knows an address take over its
// account, with or without a mailer.
func TestOneTimeCodesAreNeverInAResponse(t *testing.T) {
	owner := &user.User{ID: uuid.New(), Email: "ada@example.com"}
	for name, mail := range map[string]*mailbox{"mailer": {}, "no mailer": nil} {
		service := auth.NewService(oneUser{user: owner}, nil, nil, fixedCode{}, noLimits{}, nil, nil, nil, nil)
		if mail != nil {
			service.WithMailer(mail, nil)
		}
		h := NewAuthHandler(service)
		for _, c := range []struct {
			call http.HandlerFunc
			body string
		}{
			{h.ForgotPassword, `{"email":"ada@example.com"}`},
			{h.SendVerificationEmail, `{"user_id":"` + owner.ID.String() + `"}`},
		} {
			w := httptest.NewRecorder()
			c.call(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body)))
			if strings.Contains(w.Body.String(), oneTimeCode) {
				t.Errorf("%s: %s", name, w.Body)
			}
		}
		if mail != nil && len(mail.codes) != 2 {
			t.Errorf("%d codes emailed, want 2", len(mail.codes))
		}
	}
}
