// Package notification emails one-time codes through the platform's Xenia
// (zenia) notification service. Platform emails use Xenia's verification,
// welcome and password reset endpoints; Tantilium Learning's use its own
// templates (learning_*) through /send, with links to the learning site.
package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// ErrNotConfigured is returned when XENIA_BASE_URL is unset, so callers can
// tell the person the email could not be sent.
var ErrNotConfigured = errors.New("email delivery is not configured")

type Xenia struct {
	baseURL  string // e.g. http://zenia:8085/api/notifications
	resetURL string // the sign-in app's reset page; the code and email are added
	apiKey   string // this service's Xenia key, sent as X-API-Key
	// learningURL is Tantilium Learning's address. Unset, learners get the
	// platform's emails.
	learningURL string
	http     *http.Client
	logger   *zap.Logger
}

var _ ports.Mailer = (*Xenia)(nil)

// WithAPIKey sets the key sent as X-API-Key: Xenia requires each caller's own.
func (x *Xenia) WithAPIKey(key string) *Xenia {
	x.apiKey = strings.TrimSpace(key)
	return x
}

// WithLearningSite sets Tantilium Learning's address (LEARNING_SITE_URL), for
// its emails' links. It must be absolute; otherwise learners keep getting the
// platform's emails.
func (x *Xenia) WithLearningSite(siteURL string) *Xenia {
	siteURL = strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if parsed, err := url.Parse(siteURL); err != nil || parsed.Scheme == "" || parsed.Host == "" {
		siteURL = ""
	}
	x.learningURL = siteURL
	return x
}

func NewXenia(baseURL, resetURL string, logger *zap.Logger) *Xenia {
	return &Xenia{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		resetURL: strings.TrimSpace(resetURL),
		http:     &http.Client{Timeout: 10 * time.Second},
		logger:   logger,
	}
}

func (x *Xenia) SendVerificationCode(ctx context.Context, site ports.Site, to, firstName, lastName, userID, code string) error {
	if x.learning(site) {
		link := x.learningURL + "/verify-email?" + url.Values{"user": {userID}, "code": {code}}.Encode()
		return x.sendTemplate(ctx, "learning_verification_email", to, "Your Tantilium Learning verification code", map[string]string{
			"firstName": firstName, "code": code, "verifyLink": link, "siteUrl": x.learningURL,
		})
	}
	return x.post(ctx, "send-verification-email", map[string]string{
		"email":     to,
		"firstName": firstName,
		"lastName":  lastName,
		"otpCode":   code,
	})
}

func (x *Xenia) SendWelcome(ctx context.Context, site ports.Site, to, firstName, lastName, username string) error {
	if x.learning(site) {
		return x.sendTemplate(ctx, "learning_welcome_email", to, "Welcome to Tantilium Learning", map[string]string{
			"firstName": firstName, "siteUrl": x.learningURL, "coursesUrl": x.learningURL + "/courses",
		})
	}
	return x.post(ctx, "send-welcome-email", map[string]string{
		"email":     to,
		"firstName": firstName,
		"lastName":  lastName,
		"username":  username,
	})
}

func (x *Xenia) SendPasswordResetCode(ctx context.Context, site ports.Site, to, code string) error {
	if x.learning(site) {
		return x.sendTemplate(ctx, "learning_password_reset_email", to, "Reset your Tantilium Learning password", map[string]string{
			"code": code, "resetLink": ResetLink(x.learningURL+"/forgot-password", to, code), "siteUrl": x.learningURL,
		})
	}
	body := map[string]string{"email": to, "otpCode": code}
	if link := ResetLink(x.resetURL, to, code); link != "" {
		body["resetLink"] = link
	}
	return x.post(ctx, "send-password-reset-email", body)
}

// ResetLink adds the email and code to the reset page's address, which fills
// them in. It returns "" when the page is not configured or not absolute.
func ResetLink(page, email, code string) string {
	if page == "" {
		return ""
	}
	parsed, err := url.Parse(page)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	query := parsed.Query()
	query.Set("email", email)
	query.Set("code", code)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func (x *Xenia) learning(site ports.Site) bool {
	return site == ports.SiteLearning && x.learningURL != ""
}

// templateEscaper makes a variable safe inside template HTML: Xenia
// substitutes values verbatim, and names come from the sign-up form. & is
// left alone so links keep their query strings; on its own it can't open a
// tag or leave an attribute. Braces are escaped so a value can't inject
// another {{placeholder}}.
var templateEscaper = strings.NewReplacer(
	"<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "{", "&#123;", "}", "&#125;",
)

// sendTemplate sends one of Xenia's templates by name through /send. Xenia
// looks it up under its own app name and renders it; the subject and plain
// text, which its API requires, are only a fallback.
func (x *Xenia) sendTemplate(ctx context.Context, template, to, subject string, vars map[string]string) error {
	escaped := make(map[string]any, len(vars))
	for name, value := range vars {
		escaped[name] = templateEscaper.Replace(value)
	}
	return x.postJSON(ctx, "send", map[string]any{
		"type":              "EMAIL",
		"recipient":         to,
		"subject":           subject,
		"content":           subject,
		"templateName":      template,
		"templateVariables": escaped,
		"metadata":          map[string]any{"source": "auth-service", "site": string(ports.SiteLearning)},
	})
}

func (x *Xenia) post(ctx context.Context, path string, payload map[string]string) error {
	return x.postJSON(ctx, path, payload)
}

func (x *Xenia) postJSON(ctx context.Context, path string, payload any) error {
	if x.baseURL == "" {
		// The recipient and the code stay out of the log.
		x.logger.Warn("email not sent: XENIA_BASE_URL unset", zap.String("email", path))
		return ErrNotConfigured
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.baseURL+"/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if x.apiKey != "" {
		req.Header.Set("X-API-Key", x.apiKey)
	}
	res, err := x.http.Do(req)
	if err != nil {
		return fmt.Errorf("send %s: %w", path, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("xenia %s returned %d: %s", path, res.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}
