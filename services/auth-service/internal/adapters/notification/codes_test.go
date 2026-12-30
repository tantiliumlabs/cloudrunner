package notification

import (
	"context"
	"strings"
	"testing"
)

type captured struct{ to, subject, body, kind string }

func (c *captured) SendEmail(_ context.Context, to, subject, body, kind string) error {
	*c = captured{to, subject, body, kind}
	return nil
}

func TestCodesGoToTheOwner(t *testing.T) {
	got := &captured{}
	codes := NewCodes(got)

	if err := codes.SendVerificationCode(context.Background(), "ada@example.com", "Ada\r\n", "L", "111222"); err != nil {
		t.Fatal(err)
	}
	if got.to != "ada@example.com" || got.kind != "email_verification" || !strings.HasPrefix(got.body, "Hello Ada,\n") || !strings.Contains(got.body, "111222") {
		t.Errorf("verification: %+v", *got)
	}

	if err := codes.SendPasswordResetCode(context.Background(), "ada@example.com", "482913"); err != nil {
		t.Fatal(err)
	}
	if got.to != "ada@example.com" || got.kind != "password_reset" || !strings.Contains(got.body, "482913") || strings.Contains(got.subject, "482913") {
		t.Errorf("reset: %+v", *got)
	}
}
