// Package notification emails one-time codes to the people they are for.
package notification

import (
	"context"
	"fmt"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// Sender sends one plain-text email. smtpmail.Sender satisfies it.
type Sender interface {
	SendEmail(ctx context.Context, to, subject, body, kind string) error
}

// Codes writes the emails that carry one-time codes.
type Codes struct{ sender Sender }

var _ ports.Mailer = (*Codes)(nil)

func NewCodes(sender Sender) *Codes { return &Codes{sender: sender} }

func (c *Codes) SendVerificationCode(ctx context.Context, to, firstName, _, code string) error {
	greeting := "Hello,"
	if name := strings.Join(strings.Fields(firstName), " "); name != "" {
		greeting = "Hello " + name + ","
	}
	return c.sender.SendEmail(ctx, to, "Verify your email address", fmt.Sprintf(
		"%s\n\nYour verification code is %s. It works for 10 minutes.\n\nIf you didn't create an account, you can ignore this email.\n",
		greeting, code), "email_verification")
}

func (c *Codes) SendPasswordResetCode(ctx context.Context, to, code string) error {
	return c.sender.SendEmail(ctx, to, "Reset your password", fmt.Sprintf(
		"Hello,\n\nYour password reset code is %s. It works for 10 minutes.\n\nIf you didn't ask for it, you can ignore this email. Your password has not changed. Don't give the code to anyone.\n",
		code), "password_reset")
}
