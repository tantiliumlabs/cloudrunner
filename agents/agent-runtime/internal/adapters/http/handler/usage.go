package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

// UsageLimits gives the monthly cap in force for a tenant ("" is the
// platform); usage.Limits.
type UsageLimits interface {
	For(ctx context.Context, tenant string) usage.Limit
}

// SetUsage enables GET /api/v1/usage.
func (h *Handler) SetUsage(repo ports.UsageRepository, limits UsageLimits) {
	h.usage = repo
	h.limits = limits
}

type usageResponse struct {
	From    string              `json:"from"`
	To      string              `json:"to"` // inclusive
	GroupBy string              `json:"group_by"`
	Tenant  *string             `json:"tenant_id,omitempty"`
	Groups  []domain.UsageTotal `json:"groups"`
	Total   domain.UsageTotal   `json:"total"`
	// MonthlyLimitUSD and MonthSpentUSD are set when one tenant (or the
	// platform) is selected and it has a cap.
	MonthlyLimitUSD float64 `json:"monthly_limit_usd,omitempty"`
	MonthSpentUSD   float64 `json:"month_spent_usd,omitempty"`
}

const maxUsageRange = 366 * 24 * time.Hour

// usageReport sums metered model calls: GET /usage?from=YYYY-MM-DD&to=YYYY-MM-DD
// &group_by=tenant|model|agent|kind|day[&tenant_id=...]. A tenant user sees
// only their own tenant; platform staff see every tenant, or one with
// tenant_id ("platform" selects calls with no tenant). The default range is
// the current month.
func (h *Handler) usageReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now().UTC()
	from, to := usage.MonthStart(now), now.Truncate(24*time.Hour)
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.DateOnly, v); err != nil {
			http.Error(w, "from must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.DateOnly, v); err != nil {
			http.Error(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
	}
	end := to.Add(24 * time.Hour)
	if !end.After(from) || end.Sub(from) > maxUsageRange {
		http.Error(w, "the range must be 1 to 366 days", http.StatusBadRequest)
		return
	}
	groupBy := q.Get("group_by")
	if groupBy == "" {
		groupBy = "model"
	}

	uq := ports.UsageQuery{From: from, To: end, GroupBy: groupBy}
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	switch {
	case claims == nil:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	case claims.UserType == "customer":
		uq.TenantID = callerTenantID(claims)
		if uq.TenantID == "" {
			http.Error(w, "no tenant for this account", http.StatusForbidden)
			return
		}
		if groupBy == "tenant" {
			http.Error(w, "group_by tenant is for platform staff", http.StatusForbidden)
			return
		}
	case q.Has("tenant_id"):
		uq.TenantID = strings.TrimSpace(q.Get("tenant_id"))
		if uq.TenantID == "platform" {
			uq.TenantID = ""
		}
	default:
		uq.AllTenants = true
	}

	groups, err := h.usage.Totals(r.Context(), uq)
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown group") {
			http.Error(w, "group_by must be tenant, model, agent, kind or day", http.StatusBadRequest)
			return
		}
		slog.Error("usage report", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if groups == nil {
		groups = []domain.UsageTotal{}
	}
	resp := usageResponse{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), GroupBy: groupBy, Groups: groups}
	for _, g := range groups {
		resp.Total.Calls += g.Calls
		resp.Total.InputTokens += g.InputTokens
		resp.Total.OutputTokens += g.OutputTokens
		resp.Total.CacheReadTokens += g.CacheReadTokens
		resp.Total.CacheWriteTokens += g.CacheWriteTokens
		resp.Total.CostUSD += g.CostUSD
		resp.Total.Unpriced += g.Unpriced
	}
	if !uq.AllTenants {
		tenant := uq.TenantID
		resp.Tenant = &tenant
		var limit float64
		if h.limits != nil {
			limit = h.limits.For(r.Context(), tenant).USD
		}
		if limit > 0 {
			resp.MonthlyLimitUSD = limit
			if spent, err := h.usage.SpendSince(r.Context(), tenant, usage.MonthStart(now)); err == nil {
				resp.MonthSpentUSD = spent
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
