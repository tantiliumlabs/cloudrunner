package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/entitlements"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

// planLimitAppRepo embeds the port; only what CreateApp touches is real.
type planLimitAppRepo struct {
	ports.AppRepository
	existing int
	created  []*models.App
}

func (f *planLimitAppRepo) FindAll(_ context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	if filter.Search != "" || filter.Namespace != "" {
		return nil, 0, nil // CreateApp's duplicate-name lookup: no clash
	}
	return nil, f.existing, nil
}

func (f *planLimitAppRepo) Create(_ context.Context, app *models.App) error {
	f.created = append(f.created, app)
	return nil
}

func entitlementsStub(t *testing.T, apps int, features ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tenant_id": "tenant-a", "plan": "starter", "plan_display_name": "Starter",
			"limits":      map[string]any{"cloudspaces": 1, "apps": apps, "team_seats": 1},
			"features":    features,
			"upgrade_url": "https://platform.example.com/account",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCreateAppEnforcesPlan(t *testing.T) {
	tests := []struct {
		name     string
		existing int
		features []string
		domain   string
		userType string
		billing  string // "", "down" or "" = stub
		want     int
		wantBody string
	}{
		{name: "under the app limit", existing: 1, want: http.StatusCreated},
		{name: "at the app limit", existing: 2, want: http.StatusPaymentRequired, wantBody: "Starter plan includes 2 apps"},
		{name: "super admin is not limited", existing: 9, userType: "super_admin", want: http.StatusCreated},
		{name: "platform domain needs no feature", domain: "shop-cs.apps.example.com", want: http.StatusCreated},
		{name: "custom domain needs the feature", domain: "shop.acme.com", want: http.StatusPaymentRequired, wantBody: "Custom domains are not included"},
		{name: "custom domain with the feature", domain: "shop.acme.com", features: []string{entitlements.FeatureCustomDomains}, want: http.StatusCreated},
		{name: "billing down fails open", existing: 9, billing: "down", want: http.StatusCreated},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			billingURL := entitlementsStub(t, 2, tc.features...).URL
			if tc.billing == "down" {
				billingURL = "http://127.0.0.1:1"
			}
			repo := &planLimitAppRepo{existing: tc.existing}
			h := NewAppHandler(services.NewAppService(repo, nil, nil, nil, nil, nil, nil), nil, nil, nil, zap.NewNop()).
				WithEntitlements(entitlements.NewClient(billingURL, time.Minute))
			handler := middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret))(http.HandlerFunc(h.CreateApp))

			userType := tc.userType
			if userType == "" {
				userType = "customer"
			}
			body := `{"name":"shop","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox"`
			if tc.domain != "" {
				body += `,"configuration":{"port":80,"domain":"` + tc.domain + `"}`
			}
			body += `}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": "tenant-a", "user_type": userType}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, rec.Code, rec.Body)
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("body: %s", rec.Body)
			}
			if created := len(repo.created) == 1; created != (tc.want == http.StatusCreated) {
				t.Fatalf("created=%d", len(repo.created))
			}
			// Headers as sent: set after WriteHeader they're dropped, and the
			// wizard then can't read the new app's id (live on dev, 18 Nov).
			if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type %q, want application/json", ct)
			}
		})
	}
}

func TestIsPlatformDomain(t *testing.T) {
	for host, want := range map[string]bool{
		"shop-cs.apps.example.com":  true,
		"SHOP-CS.Apps.Example.com.": true,
		"apps.example.com":          true,
		"evilapps.example.com":      false,
		"shop.acme.com":             false,
		"apps.example.com.evil.com": false,
	} {
		if got := kubernetesadapter.IsPlatformDomain(host); got != want {
			t.Errorf("%s: want %v, got %v", host, want, got)
		}
	}
}
