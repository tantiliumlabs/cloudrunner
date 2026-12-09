package handler

import (
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

// Monthly AI spend caps that platform staff set (in Symphony). A setting
// overrides the AGENT_*_MONTHLY_BUDGET_USD env values; removing it falls back.
//
//	GET    /api/v1/usage/limits           staff
//	PUT    /api/v1/usage/limits/{scope}   super admin, {"monthly_usd": 50}
//	DELETE /api/v1/usage/limits/{scope}   super admin
//
// scope is "platform", "tenant_default" or a tenant ID.

// maxMonthlyUSD guards against a typo turning a cap off in effect.
const maxMonthlyUSD = 1_000_000

var tenantScope = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// SetSpendLimits enables the limits API. limits is invalidated after every
// change so the new cap applies at once on this replica (others within its
// cache window).
func (h *Handler) SetSpendLimits(repo ports.SpendLimitRepository, limits *usage.Limits) {
	h.spendLimits = repo
	h.limitCache = limits
}

type spendLimitsResponse struct {
	Platform      usage.Limit         `json:"platform"`
	TenantDefault usage.Limit         `json:"tenant_default"`
	Env           envLimits           `json:"env"`
	Tenants       []domain.SpendLimit `json:"tenants"`
}

type envLimits struct {
	PerTenantUSD float64 `json:"per_tenant_usd"`
	PlatformUSD  float64 `json:"platform_usd"`
}

func staffOnly(w http.ResponseWriter, r *http.Request, superAdmin bool) (*authMiddleware.Claims, bool) {
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	switch {
	case claims == nil:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	case claims.UserType == "customer", superAdmin && claims.UserType != "super_admin":
		http.Error(w, "spend limits are for platform staff", http.StatusForbidden)
		return nil, false
	}
	return claims, true
}

func (h *Handler) listSpendLimits(w http.ResponseWriter, r *http.Request) {
	if _, ok := staffOnly(w, r, false); !ok {
		return
	}
	rows, err := h.spendLimits.ListSpendLimits(r.Context())
	if err != nil {
		slog.Error("list spend limits", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	resp := spendLimitsResponse{Tenants: []domain.SpendLimit{}}
	if h.limitCache != nil {
		resp.Env = envLimits{PerTenantUSD: h.limitCache.EnvTenant, PlatformUSD: h.limitCache.EnvPlatform}
		resp.Platform = usage.Limit{USD: h.limitCache.EnvPlatform, Source: usage.SourceEnv}
		resp.TenantDefault = usage.Limit{USD: h.limitCache.EnvTenant, Source: usage.SourceEnv}
	}
	for _, l := range rows {
		switch l.Scope {
		case domain.ScopePlatform:
			resp.Platform = usage.Limit{USD: l.MonthlyUSD, Source: usage.SourceSetting}
		case domain.ScopeTenantDefault:
			resp.TenantDefault = usage.Limit{USD: l.MonthlyUSD, Source: usage.SourceSetting}
		default:
			resp.Tenants = append(resp.Tenants, l)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func validScope(scope string) bool {
	return scope == domain.ScopePlatform || scope == domain.ScopeTenantDefault || tenantScope.MatchString(scope)
}

func (h *Handler) putSpendLimit(w http.ResponseWriter, r *http.Request) {
	claims, ok := staffOnly(w, r, true)
	if !ok {
		return
	}
	scope := strings.TrimSpace(chi.URLParam(r, "scope"))
	if !validScope(scope) {
		http.Error(w, "scope must be platform, tenant_default or a tenant ID", http.StatusBadRequest)
		return
	}
	var body struct {
		MonthlyUSD *float64 `json:"monthly_usd"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.MonthlyUSD == nil {
		http.Error(w, "monthly_usd is required", http.StatusBadRequest)
		return
	}
	v := *body.MonthlyUSD
	if math.IsNaN(v) || v < 0 || v > maxMonthlyUSD {
		http.Error(w, "monthly_usd must be between 0 (no cap) and 1000000", http.StatusBadRequest)
		return
	}
	by := claims.Email
	if by == "" {
		by = claims.UserID
	}
	l := &domain.SpendLimit{Scope: scope, MonthlyUSD: math.Round(v*100) / 100, UpdatedBy: by, UpdatedAt: time.Now().UTC()}
	if err := h.spendLimits.PutSpendLimit(r.Context(), l); err != nil {
		slog.Error("put spend limit", "scope", scope, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if h.limitCache != nil {
		h.limitCache.Invalidate()
	}
	slog.Info("spend limit set", "scope", scope, "monthly_usd", l.MonthlyUSD, "by", by)
	writeJSON(w, http.StatusOK, l)
}

func (h *Handler) deleteSpendLimit(w http.ResponseWriter, r *http.Request) {
	claims, ok := staffOnly(w, r, true)
	if !ok {
		return
	}
	scope := strings.TrimSpace(chi.URLParam(r, "scope"))
	if !validScope(scope) {
		http.Error(w, "scope must be platform, tenant_default or a tenant ID", http.StatusBadRequest)
		return
	}
	if err := h.spendLimits.DeleteSpendLimit(r.Context(), scope); err != nil {
		slog.Error("delete spend limit", "scope", scope, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if h.limitCache != nil {
		h.limitCache.Invalidate()
	}
	slog.Info("spend limit removed", "scope", scope, "by", claims.Email)
	w.WriteHeader(http.StatusNoContent)
}
