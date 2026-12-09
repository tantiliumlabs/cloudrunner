package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

type fakeLimits struct {
	rows map[string]domain.SpendLimit
}

func (f *fakeLimits) ListSpendLimits(context.Context) ([]domain.SpendLimit, error) {
	out := []domain.SpendLimit{}
	for _, l := range f.rows {
		out = append(out, l)
	}
	return out, nil
}
func (f *fakeLimits) PutSpendLimit(_ context.Context, l *domain.SpendLimit) error {
	f.rows[l.Scope] = *l
	return nil
}
func (f *fakeLimits) DeleteSpendLimit(_ context.Context, scope string) error {
	delete(f.rows, scope)
	return nil
}

func limitsRouter(repo *fakeLimits, limits *usage.Limits) http.Handler {
	h := &Handler{}
	h.SetSpendLimits(repo, limits)
	r := chi.NewRouter()
	r.Use(authMiddleware.RequireAuth(authMiddleware.NewJWTAuth(testSecret)))
	r.Get("/usage/limits", h.listSpendLimits)
	r.Put("/usage/limits/{scope}", h.putSpendLimit)
	r.Delete("/usage/limits/{scope}", h.deleteSpendLimit)
	return r
}

func do(r http.Handler, method, path, tok, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSpendLimitsAPI(t *testing.T) {
	repo := &fakeLimits{rows: map[string]domain.SpendLimit{}}
	limits := usage.NewLimits(repo, 25, 200)
	r := limitsRouter(repo, limits)
	admin := token(t, "super_admin", "")

	// Tenants can neither read nor change caps.
	tenant := token(t, "customer", "t1")
	if w := do(r, http.MethodGet, "/usage/limits", tenant, ""); w.Code != http.StatusForbidden {
		t.Fatalf("tenant read: %d", w.Code)
	}
	if w := do(r, http.MethodPut, "/usage/limits/t1", tenant, `{"monthly_usd":1000}`); w.Code != http.StatusForbidden {
		t.Fatalf("tenant write: %d", w.Code)
	}

	// Bad input.
	for _, c := range []struct{ path, body string }{
		{"/usage/limits/platform", `{}`},
		{"/usage/limits/platform", `{"monthly_usd":-1}`},
		{"/usage/limits/platform", `{"monthly_usd":2000000}`},
		{"/usage/limits/bad%20scope", `{"monthly_usd":5}`},
	} {
		if w := do(r, http.MethodPut, c.path, admin, c.body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s %s: %d", c.path, c.body, w.Code)
		}
	}

	// Before any setting: env values.
	if limits.For(context.Background(), "t1").USD != 25 {
		t.Fatal("env default")
	}

	for scope, v := range map[string]string{"platform": "500", "tenant_default": "40", "t1": "12.345"} {
		if w := do(r, http.MethodPut, "/usage/limits/"+scope, admin, `{"monthly_usd":`+v+`}`); w.Code != http.StatusOK {
			t.Fatalf("put %s: %d %s", scope, w.Code, w.Body)
		}
	}
	if repo.rows["t1"].MonthlyUSD != 12.35 || repo.rows["t1"].UpdatedBy != "u1@example.com" {
		t.Fatalf("stored %+v", repo.rows["t1"])
	}
	// The change applies at once (cache invalidated).
	if got := limits.For(context.Background(), "t1"); got.USD != 12.35 || got.Source != usage.SourceTenant {
		t.Fatalf("applied: %+v", got)
	}

	w := do(r, http.MethodGet, "/usage/limits", admin, "")
	var body spendLimitsResponse
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusOK || body.Platform.USD != 500 || body.TenantDefault.USD != 40 ||
		len(body.Tenants) != 1 || body.Env.PerTenantUSD != 25 || body.Env.PlatformUSD != 200 {
		t.Fatalf("list %d %+v", w.Code, body)
	}

	if w := do(r, http.MethodDelete, "/usage/limits/t1", admin, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if got := limits.For(context.Background(), "t1"); got.USD != 40 || got.Source != usage.SourceSetting {
		t.Fatalf("after delete falls back to default: %+v", got)
	}
}
