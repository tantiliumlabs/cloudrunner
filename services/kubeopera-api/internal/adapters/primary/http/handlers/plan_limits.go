package handlers

import (
	"net/http"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/entitlements"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
)

// allowedByPlan enforces the tenant's billing plan before an app is
// created (billing review C6): the app-count limit, and the custom_domains
// feature when a domain outside the platform's apps domain is requested.
// It writes a 402 with an upgrade link and returns false when refused.
//
// The returned report func must be called once the app exists: it tells
// billing-service the new app count (fire-and-forget) for 80%/100% usage
// emails. A refusal at the app limit is reported right away.
//
// It fails open: if billing-service or the app count is unavailable the
// request is allowed and logged at error level. Super admins are not
// limited, and enforcement is off when BILLING_SERVICE_BASE_URL is unset.
func (h *AppHandler) allowedByPlan(w http.ResponseWriter, r *http.Request, domain string) (bool, func()) {
	noop := func() {}
	ctx := r.Context()
	tenantID := middleware.GetTenantID(ctx)
	if !h.entitlements.Enabled() || tenantID == "" || middleware.GetUserType(ctx) == "super_admin" {
		return true, noop
	}
	auth := r.Header.Get("Authorization")
	ent, err := h.entitlements.Get(ctx, tenantID, auth)
	if err != nil {
		h.logger.Error("plan limits: entitlements unavailable, allowing app create",
			zap.String("tenant", tenantID), zap.Error(err))
		return true, noop
	}

	if domain != "" && !kubernetesadapter.IsPlatformDomain(domain) {
		if denial := ent.CheckFeature(entitlements.FeatureCustomDomains); denial != nil {
			entitlements.WriteDenial(w, denial)
			return false, noop
		}
	}

	if !ent.HasLimit(entitlements.ResourceApps) {
		return true, noop
	}
	current, err := h.appService.CountApps(ctx, tenantID)
	if err != nil {
		h.logger.Error("plan limits: counting apps failed, allowing app create",
			zap.String("tenant", tenantID), zap.Error(err))
		return true, noop
	}
	if denial := ent.CheckLimit(entitlements.ResourceApps, current); denial != nil {
		h.entitlements.ReportUsage(ctx, auth, entitlements.ResourceApps, current)
		entitlements.WriteDenial(w, denial)
		return false, noop
	}
	return true, func() { h.entitlements.ReportUsage(ctx, auth, entitlements.ResourceApps, current+1) }
}
