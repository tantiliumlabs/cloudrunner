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
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// billingStub serves GET /api/v1/billing/entitlements for tenant.
func billingStub(t *testing.T, tenant string, cloudspaces, seats int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tenant_id": tenant, "plan": "starter", "plan_display_name": "Starter",
			"limits":      map[string]any{"cloudspaces": cloudspaces, "apps": 2, "team_seats": seats},
			"upgrade_url": "https://platform.example.com/account",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func requestAs(roles []string, userID string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer tok")
	ctx := context.WithValue(r.Context(), middleware.ContextKeyRoles, roles)
	ctx = context.WithValue(ctx, middleware.ContextKeyUserID, userID)
	return r.WithContext(ctx)
}

func TestAllowedByPlan(t *testing.T) {
	tenant := uuid.New()
	billing := billingStub(t, tenant.String(), 1, 3)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer down.Close()

	count := func(n int) func() (int, error) { return func() (int, error) { return n, nil } }
	tests := []struct {
		name    string
		client  *entitlements.Client
		roles   []string
		count   func() (int, error)
		allowed bool
	}{
		{"under the limit", entitlements.NewClient(billing.URL, time.Minute), []string{"Tenant Admin"}, count(0), true},
		{"at the limit", entitlements.NewClient(billing.URL, time.Minute), []string{"Tenant Admin"}, count(1), false},
		{"super admin is not limited", entitlements.NewClient(billing.URL, time.Minute), []string{"Super Admin"}, count(9), true},
		{"enforcement disabled", entitlements.NewClient("", 0), []string{"Customer"}, count(9), true},
		{"billing down fails open", entitlements.NewClient(down.URL, 0), []string{"Customer"}, count(9), true},
		{"count failure fails open", entitlements.NewClient(billing.URL, 0), []string{"Customer"},
			func() (int, error) { return 0, errors.New("db down") }, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			got, report := allowedByPlan(rec, requestAs(tc.roles, uuid.NewString()), tc.client, tenant, entitlements.ResourceCloudSpaces, tc.count)
			report() // must always be safe to call
			if got != tc.allowed {
				t.Fatalf("allowed=%v", got)
			}
			if !tc.allowed {
				if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), `"upgrade_url":"https://platform.example.com/account"`) {
					t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
				}
			} else if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Fatalf("allowed request must not write a response: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// Fakes embed the port interfaces; only the methods Create uses are real.
type planLimitCloudRepo struct {
	ports.CloudSpaceRepository
	count   int
	created []*cloudspace.CloudSpace
}

func (f *planLimitCloudRepo) CountByTenantID(context.Context, uuid.UUID) (int, error) {
	return f.count, nil
}
func (f *planLimitCloudRepo) Create(_ context.Context, s *cloudspace.CloudSpace) error {
	f.created = append(f.created, s)
	return nil
}

type planLimitUserRepo struct {
	ports.UserRepository
	users map[uuid.UUID]*user.User
}

func (f *planLimitUserRepo) GetByID(_ context.Context, id uuid.UUID) (*user.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return nil, errors.New("not found")
}

func TestCloudSpaceCreateEnforcesPlanLimit(t *testing.T) {
	tenant, caller := uuid.New(), uuid.New()
	billing := billingStub(t, tenant.String(), 1, 3)

	for _, tc := range []struct {
		existing int
		wantCode int
	}{
		{existing: 0, wantCode: http.StatusCreated},
		{existing: 1, wantCode: http.StatusPaymentRequired},
	} {
		cloud := &planLimitCloudRepo{count: tc.existing}
		users := &planLimitUserRepo{users: map[uuid.UUID]*user.User{caller: {ID: caller, TenantID: &tenant}}}
		h := NewCloudSpaceHandler(cloud, nil, users, "").WithEntitlements(entitlements.NewClient(billing.URL, time.Minute))

		r := requestAs([]string{"Customer"}, caller.String())
		r.Body = io.NopCloser(strings.NewReader(`{"space_name":"prod"}`))
		rec := httptest.NewRecorder()
		h.Create(rec, r)

		if rec.Code != tc.wantCode {
			t.Fatalf("existing=%d: want %d, got %d %s", tc.existing, tc.wantCode, rec.Code, rec.Body)
		}
		if wantCreated := tc.wantCode == http.StatusCreated; (len(cloud.created) == 1) != wantCreated {
			t.Fatalf("existing=%d: created=%d", tc.existing, len(cloud.created))
		}
		if tc.wantCode == http.StatusPaymentRequired && !strings.Contains(rec.Body.String(), "Starter plan includes 1 CloudSpace") {
			t.Fatalf("message: %s", rec.Body)
		}
	}
}

// After a successful create, the new count is reported to billing-service
// (for 80%/100% usage emails); a refused create reports the full count.
func TestCloudSpaceCreateReportsUsage(t *testing.T) {
	tenant, caller := uuid.New(), uuid.New()
	reports := make(chan string, 4)
	billing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/billing/usage-report" {
			body, _ := io.ReadAll(r.Body)
			reports <- string(body)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tenant_id": tenant.String(), "plan": "pro", "plan_display_name": "Pro",
			"limits": map[string]any{"cloudspaces": 5},
		})
	}))
	defer billing.Close()

	for _, tc := range []struct {
		existing int
		want     string
	}{
		{existing: 3, want: `"used":4`}, // created the 4th
		{existing: 5, want: `"used":5`}, // refused at the limit
	} {
		cloud := &planLimitCloudRepo{count: tc.existing}
		users := &planLimitUserRepo{users: map[uuid.UUID]*user.User{caller: {ID: caller, TenantID: &tenant}}}
		h := NewCloudSpaceHandler(cloud, nil, users, "").WithEntitlements(entitlements.NewClient(billing.URL, time.Minute))
		r := requestAs([]string{"Customer"}, caller.String())
		r.Body = io.NopCloser(strings.NewReader(`{"space_name":"prod"}`))
		h.Create(httptest.NewRecorder(), r)

		select {
		case body := <-reports:
			if !strings.Contains(body, tc.want) || !strings.Contains(body, `"resource":"cloudspaces"`) {
				t.Fatalf("existing=%d: report %s, want %s", tc.existing, body, tc.want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("existing=%d: no usage report", tc.existing)
		}
	}
}

// A quota can be left at 0 (unlimited) or set, never negative; a refused
// create mustn't count against the plan.
func TestCloudSpaceCreateQuota(t *testing.T) {
	tenant, caller := uuid.New(), uuid.New()
	billing := billingStub(t, tenant.String(), 5, 3)
	for _, tc := range []struct {
		body     string
		wantCode int
	}{
		{`{"space_name":"prod","cpu":4,"memory":8192}`, http.StatusCreated},
		{`{"space_name":"prod","cpu":-1}`, http.StatusBadRequest},
		{`{"space_name":"prod","memory":-512}`, http.StatusBadRequest},
	} {
		cloud := &planLimitCloudRepo{}
		users := &planLimitUserRepo{users: map[uuid.UUID]*user.User{caller: {ID: caller, TenantID: &tenant}}}
		h := NewCloudSpaceHandler(cloud, nil, users, "").WithEntitlements(entitlements.NewClient(billing.URL, time.Minute))
		r := requestAs([]string{"Customer"}, caller.String())
		r.Body = io.NopCloser(strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		h.Create(rec, r)
		if rec.Code != tc.wantCode {
			t.Fatalf("%s: want %d, got %d %s", tc.body, tc.wantCode, rec.Code, rec.Body)
		}
		if tc.wantCode == http.StatusCreated && (cloud.created[0].CPU != 4 || cloud.created[0].Memory != 8192) {
			t.Fatalf("quota not stored: %+v", cloud.created[0])
		}
	}
}
