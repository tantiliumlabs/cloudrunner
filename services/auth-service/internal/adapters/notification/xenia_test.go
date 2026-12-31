package notification

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

func TestSendsCodesToXenia(t *testing.T) {
	var paths []string
	var bodies []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
	}))
	defer server.Close()

	mailer := NewXenia(server.URL+"/api/notifications/", "https://app.example/auth/reset-password", zap.NewNop())
	if err := mailer.SendVerificationCode(context.Background(), ports.SitePlatform, "a@example.com", "Ada", "O", "u-1", "123456"); err != nil {
		t.Fatal(err)
	}
	if err := mailer.SendPasswordResetCode(context.Background(), ports.SitePlatform, "a+b@example.com", "654321"); err != nil {
		t.Fatal(err)
	}

	if paths[0] != "/api/notifications/send-verification-email" || bodies[0]["otpCode"] != "123456" || bodies[0]["firstName"] != "Ada" {
		t.Fatalf("verification request: %s %v", paths[0], bodies[0])
	}
	if paths[1] != "/api/notifications/send-password-reset-email" || bodies[1]["otpCode"] != "654321" {
		t.Fatalf("reset request: %s %v", paths[1], bodies[1])
	}
	link, err := url.Parse(bodies[1]["resetLink"])
	if err != nil || link.Host != "app.example" || link.Query().Get("email") != "a+b@example.com" || link.Query().Get("code") != "654321" {
		t.Fatalf("reset link: %q", bodies[1]["resetLink"])
	}
}

func TestReportsFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "template missing", http.StatusBadRequest)
	}))
	defer server.Close()

	if err := NewXenia(server.URL, "", zap.NewNop()).SendPasswordResetCode(context.Background(), ports.SitePlatform, "a@example.com", "1"); err == nil {
		t.Fatal("expected an error for a 400 from Xenia")
	}
	if err := NewXenia("", "", zap.NewNop()).SendVerificationCode(context.Background(), ports.SitePlatform, "a@example.com", "", "", "u-1", "1"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want ErrNotConfigured, got %v", err)
	}
}

func TestResetLinkNeedsAnAbsolutePage(t *testing.T) {
	for _, page := range []string{"", "/auth/reset-password", "::"} {
		if link := ResetLink(page, "a@example.com", "1"); link != "" {
			t.Fatalf("ResetLink(%q) = %q", page, link)
		}
	}
}

func TestSendsTheAPIKey(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-API-Key")
	}))
	defer server.Close()

	if err := NewXenia(server.URL, "", zap.NewNop()).WithAPIKey(" k-123 ").SendPasswordResetCode(context.Background(), ports.SitePlatform, "a@example.com", "1"); err != nil {
		t.Fatal(err)
	}
	if got != "k-123" {
		t.Fatalf("X-API-Key = %q", got)
	}
}

type xeniaCall struct {
	path string
	body map[string]any
}

func recordXenia(t *testing.T) (*httptest.Server, *[]xeniaCall) {
	calls := &[]xeniaCall{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*calls = append(*calls, xeniaCall{r.URL.Path, body})
	}))
	t.Cleanup(server.Close)
	return server, calls
}

func TestLearnersGetLearningEmails(t *testing.T) {
	server, calls := recordXenia(t)
	mailer := NewXenia(server.URL, "https://app.example/auth/reset-password", zap.NewNop()).
		WithLearningSite("https://learning.example/")
	ctx := context.Background()
	if err := mailer.SendVerificationCode(ctx, ports.SiteLearning, "a+b@example.com", `Ada <b>{{code}}</b>`, "O", "u-1", "123456"); err != nil {
		t.Fatal(err)
	}
	if err := mailer.SendWelcome(ctx, ports.SiteLearning, "a@example.com", "Ada", "O", "ada"); err != nil {
		t.Fatal(err)
	}
	if err := mailer.SendPasswordResetCode(ctx, ports.SiteLearning, "a+b@example.com", "654321"); err != nil {
		t.Fatal(err)
	}

	want := []string{"learning_verification_email", "learning_welcome_email", "learning_password_reset_email"}
	for i, call := range *calls {
		if call.path != "/send" || call.body["templateName"] != want[i] || call.body["subject"] == "" || call.body["content"] == "" {
			t.Fatalf("call %d: %s %v", i, call.path, call.body)
		}
	}
	verify := (*calls)[0].body["templateVariables"].(map[string]any)
	if verify["firstName"] != "Ada &lt;b&gt;&#123;&#123;code&#125;&#125;&lt;/b&gt;" || verify["code"] != "123456" {
		t.Fatalf("variables should be escaped: %v", verify)
	}
	if verify["verifyLink"] != "https://learning.example/verify-email?code=123456&user=u-1" || verify["siteUrl"] != "https://learning.example" {
		t.Fatalf("verify link %v", verify["verifyLink"])
	}
	if (*calls)[1].body["templateVariables"].(map[string]any)["coursesUrl"] != "https://learning.example/courses" {
		t.Fatalf("welcome %v", (*calls)[1].body)
	}
	reset, _ := url.Parse((*calls)[2].body["templateVariables"].(map[string]any)["resetLink"].(string))
	if reset == nil || reset.Host != "learning.example" || reset.Path != "/forgot-password" || reset.Query().Get("email") != "a+b@example.com" || reset.Query().Get("code") != "654321" {
		t.Fatalf("reset link %v", reset)
	}
}

// Without LEARNING_SITE_URL, or for anyone else, the platform's emails go out.
func TestPlatformEmailsUnlessTheLearningSiteIsSet(t *testing.T) {
	server, calls := recordXenia(t)
	ctx := context.Background()
	_ = NewXenia(server.URL, "", zap.NewNop()).SendWelcome(ctx, ports.SiteLearning, "a@example.com", "Ada", "O", "ada")
	_ = NewXenia(server.URL, "", zap.NewNop()).WithLearningSite("not a url").SendWelcome(ctx, ports.SiteLearning, "a@example.com", "Ada", "O", "ada")
	_ = NewXenia(server.URL, "", zap.NewNop()).WithLearningSite("https://learning.example").SendWelcome(ctx, ports.SitePlatform, "a@example.com", "Ada", "O", "ada")
	for _, call := range *calls {
		if call.path != "/send-welcome-email" {
			t.Fatalf("got %s", call.path)
		}
	}
	if len(*calls) != 3 {
		t.Fatalf("%d calls", len(*calls))
	}
}

func TestParseSite(t *testing.T) {
	for value, want := range map[string]ports.Site{"learning": ports.SiteLearning, " Learning ": ports.SiteLearning, "": ports.SitePlatform, "evil.example": ports.SitePlatform} {
		if got := ports.ParseSite(value); got != want {
			t.Fatalf("%q: %q", value, got)
		}
	}
}
