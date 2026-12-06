package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

const (
	tenantA = "0110bf2b-98ff-48f7-b75a-bb82789291c4"
	tenantB = "2c0e3a1e-5d2b-4b7e-9f39-1f6d6a9c0b11"
)

type fakeOwners struct {
	owner string
	err   error
	asked int
}

func (f *fakeOwners) Owner(context.Context, string, string) (string, error) {
	f.asked++
	return f.owner, f.err
}

func TestCreateAppTenant(t *testing.T) {
	tests := []struct {
		name     string
		userType string
		token    string // tenant in the JWT
		acting   string
		owners   *fakeOwners
		want     int
		wantBody string
		tenant   string
	}{
		{name: "tenant user keeps their tenant", userType: "customer", token: tenantA, owners: &fakeOwners{owner: tenantB}, want: 201, tenant: tenantA},
		{name: "tenant user can't act for another", userType: "customer", token: tenantA, acting: tenantB, owners: &fakeOwners{owner: tenantB}, want: 201, tenant: tenantA},
		{name: "super admin gets the cloudspace's tenant", userType: "super_admin", owners: &fakeOwners{owner: tenantA}, want: 201, tenant: tenantA},
		{name: "super admin names the owner", userType: "super_admin", acting: tenantA, owners: &fakeOwners{owner: tenantA}, want: 201, tenant: tenantA},
		{name: "super admin names another tenant", userType: "super_admin", acting: tenantB, owners: &fakeOwners{owner: tenantA}, want: 400, wantBody: "belongs to another tenant"},
		{name: "platform cloudspace has no tenant", userType: "super_admin", owners: &fakeOwners{}, want: 201, tenant: ""},
		{name: "platform cloudspace refuses a tenant", userType: "super_admin", acting: tenantA, owners: &fakeOwners{}, want: 400, wantBody: "belongs to the platform"},
		{name: "unknown cloudspace", userType: "super_admin", owners: &fakeOwners{err: errCloudSpaceNotFound}, want: 400, wantBody: "wasn't found"},
		{name: "auth-service down", userType: "super_admin", owners: &fakeOwners{err: errors.New("dial tcp: refused")}, want: 502, wantBody: "Couldn't check"},
		{name: "acting tenant must be an ID", userType: "super_admin", acting: "not-a-uuid", owners: &fakeOwners{owner: tenantA}, want: 201, tenant: tenantA},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &planLimitAppRepo{}
			h := NewAppHandler(services.NewAppService(repo, nil, nil, nil, nil, nil, nil), nil, nil, nil, zap.NewNop()).
				WithCloudSpaceOwners(tc.owners)
			handler := middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret))(http.HandlerFunc(h.CreateApp))
			target := "/api/v1/apps"
			if tc.acting != "" {
				target += "?acting_tenant=" + tc.acting
			}
			req := httptest.NewRequest(http.MethodPost, target,
				strings.NewReader(`{"name":"shop","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox"}`))
			req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": tc.token, "user_type": tc.userType}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, rec.Code, rec.Body)
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("body: %s", rec.Body)
			}
			if tc.want != 201 {
				if len(repo.created) != 0 {
					t.Fatalf("created an app on a refusal")
				}
				return
			}
			if len(repo.created) != 1 || repo.created[0].TenantID != tc.tenant {
				t.Fatalf("want tenant %q, got %+v", tc.tenant, repo.created)
			}
			if tc.userType != "super_admin" && tc.owners.asked != 0 {
				t.Fatalf("looked up the owner for a tenant user")
			}
		})
	}
}

func TestAuthServiceCloudSpaces(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/cloudspaces/owned":
			_, _ = io.WriteString(w, `{"data":{"space_id":"owned","tenant_id":"`+tenantA+`"}}`)
		case "/api/v1/cloudspaces/platform":
			_, _ = io.WriteString(w, `{"data":{"space_id":"platform","tenant_id":null}}`)
		case "/api/v1/cloudspaces/broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	owners := NewAuthServiceCloudSpaces(srv.URL + "/")

	if got, err := owners.Owner(context.Background(), "Bearer t", "owned"); err != nil || got != tenantA {
		t.Fatalf("owned: %q %v", got, err)
	}
	if gotAuth != "Bearer t" {
		t.Fatalf("caller's token not forwarded: %q", gotAuth)
	}
	if got, err := owners.Owner(context.Background(), "Bearer t", "platform"); err != nil || got != "" {
		t.Fatalf("platform: %q %v", got, err)
	}
	if _, err := owners.Owner(context.Background(), "Bearer t", "missing"); !errors.Is(err, errCloudSpaceNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := owners.Owner(context.Background(), "Bearer t", "broken"); err == nil || errors.Is(err, errCloudSpaceNotFound) {
		t.Fatalf("broken: %v", err)
	}
}

func TestBuildsActForTenant(t *testing.T) {
	var gotTenant, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("tenant_id")
		if r.Method == http.MethodPost {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotTenant, _ = body["tenant_id"].(string)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	h := NewBuildHandler(srv.URL, "key", nil, zap.NewNop())
	mw := middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret))

	tests := []struct {
		name, userType, token, acting, want string
	}{
		{name: "tenant user", userType: "customer", token: tenantA, acting: tenantB, want: tenantA},
		{name: "super admin acting", userType: "super_admin", acting: tenantB, want: tenantB},
		{name: "super admin on the platform", userType: "super_admin", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := ""
			if tc.acting != "" {
				q = "?acting_tenant=" + tc.acting
			}
			auth := "Bearer " + token(t, jwt.MapClaims{"tenant_id": tc.token, "user_type": tc.userType})

			req := httptest.NewRequest(http.MethodPost, "/api/v1/builds"+q, strings.NewReader(`{"app_id":"shop","tenant_id":"forged"}`))
			req.Header.Set("Authorization", auth)
			mw(http.HandlerFunc(h.CreateBuild)).ServeHTTP(httptest.NewRecorder(), req)
			if gotTenant != tc.want {
				t.Fatalf("create: want tenant %q, got %q", tc.want, gotTenant)
			}

			req = httptest.NewRequest(http.MethodGet, "/api/v1/builds"+q, nil)
			req.Header.Set("Authorization", auth)
			mw(http.HandlerFunc(h.ListBuilds)).ServeHTTP(httptest.NewRecorder(), req)
			if gotQuery != tc.want {
				t.Fatalf("list: want tenant %q, got %q", tc.want, gotQuery)
			}
		})
	}
}
