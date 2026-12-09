package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

type fakeUsage struct {
	got   ports.UsageQuery
	spent float64
}

func (f *fakeUsage) RecordUsage(context.Context, *domain.LLMUsage) error { return nil }
func (f *fakeUsage) SpendSince(context.Context, string, time.Time) (float64, error) {
	return f.spent, nil
}
func (f *fakeUsage) Totals(_ context.Context, q ports.UsageQuery) ([]domain.UsageTotal, error) {
	f.got = q
	return []domain.UsageTotal{{Key: "anthropic/claude-sonnet-5-5", Calls: 2, CostUSD: 1.5}, {Key: "local/qwen3", Calls: 1}}, nil
}
func (f *fakeUsage) RunTotals(context.Context, string) (domain.UsageTotal, string, error) {
	return domain.UsageTotal{}, "", nil
}

const testSecret = "test-secret"

func token(t *testing.T, userType, tenant string) string {
	t.Helper()
	claims := jwt.MapClaims{"user_id": "u1", "email": "u1@example.com", "user_type": userType, "exp": time.Now().Add(time.Hour).Unix()}
	if tenant != "" {
		claims["tenant_id"] = tenant
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func getUsage(t *testing.T, f *fakeUsage, limits UsageLimits, tok, query string) (*httptest.ResponseRecorder, usageResponse) {
	t.Helper()
	h := &Handler{}
	h.SetUsage(f, limits)
	r := chi.NewRouter()
	r.Use(authMiddleware.RequireAuth(authMiddleware.NewJWTAuth(testSecret)))
	r.Get("/usage", h.usageReport)
	req := httptest.NewRequest(http.MethodGet, "/usage"+query, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var body usageResponse
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w, body
}

func TestUsageTenantSeesOnlyItsOwn(t *testing.T) {
	f := &fakeUsage{spent: 3}
	w, body := getUsage(t, f, usage.NewLimits(nil, 10, 0), token(t, "customer", "t1"), "?tenant_id=t2&group_by=model")
	if w.Code != http.StatusOK || f.got.AllTenants || f.got.TenantID != "t1" {
		t.Fatalf("status %d query %+v", w.Code, f.got)
	}
	if body.Total.Calls != 3 || body.Total.CostUSD != 1.5 || body.MonthlyLimitUSD != 10 || body.MonthSpentUSD != 3 || body.Tenant == nil || *body.Tenant != "t1" {
		t.Fatalf("body %+v", body)
	}
	if w, _ := getUsage(t, f, usage.NewLimits(nil, 0, 0), token(t, "customer", "t1"), "?group_by=tenant"); w.Code != http.StatusForbidden {
		t.Fatalf("customer group_by tenant: %d", w.Code)
	}
}

func TestUsageStaffScopes(t *testing.T) {
	f := &fakeUsage{}
	staff := token(t, "admin", "")
	if w, body := getUsage(t, f, usage.NewLimits(nil, 0, 0), staff, "?group_by=tenant&from=2026-11-01&to=2026-11-13"); w.Code != http.StatusOK || !f.got.AllTenants || body.Tenant != nil {
		t.Fatalf("all tenants: %d %+v", w.Code, f.got)
	}
	if !f.got.From.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !f.got.To.Equal(time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("range %v - %v (to is inclusive)", f.got.From, f.got.To)
	}
	if w, body := getUsage(t, f, usage.NewLimits(nil, 0, 100), staff, "?tenant_id=platform"); w.Code != http.StatusOK || f.got.AllTenants || f.got.TenantID != "" || body.MonthlyLimitUSD != 100 {
		t.Fatalf("platform: %d %+v %+v", w.Code, f.got, body)
	}
	for _, q := range []string{"?from=13-11-2026", "?from=2026-11-10&to=2026-11-01", "?from=2024-01-01&to=2026-11-01"} {
		if w, _ := getUsage(t, f, usage.NewLimits(nil, 0, 0), staff, q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
}
