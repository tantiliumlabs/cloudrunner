package handlers

import (
	"log"
	"net/http"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
)

// allowedByPlan enforces the tenant's billing plan limit for resource
// before one more is created (billing review C6). It writes a 402 with an
// upgrade link and returns false when the limit is reached.
//
// The returned report func must be called after the resource was created:
// it tells the entitlements API the new count (fire-and-forget) for 80%/100%
// usage emails. A refusal is reported right away.
//
// It fails open: if the entitlements API or the count is unavailable the
// request is allowed and the failure logged, so a billing outage never
// blocks tenants. Super Admins are not limited, and enforcement is off
// when ENTITLEMENTS_BASE_URL is unset.
func allowedByPlan(w http.ResponseWriter, r *http.Request, client *entitlements.Client, tenantID uuid.UUID, resource string, count func() (int, error)) (bool, func()) {
	noop := func() {}
	if !client.Enabled() {
		return true, noop
	}
	roles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(roles, "Super Admin") {
		return true, noop
	}
	ent, err := client.Get(r.Context(), tenantID.String(), r.Header.Get("Authorization"))
	if err != nil {
		log.Printf("ERROR plan limits: entitlements unavailable, allowing %s for tenant %s: %v", resource, tenantID, err)
		return true, noop
	}
	current, err := count()
	if err != nil {
		log.Printf("ERROR plan limits: counting %s for tenant %s failed, allowing: %v", resource, tenantID, err)
		return true, noop
	}
	if !ent.HasLimit(resource) {
		return true, noop // unlimited: nothing to warn about
	}
	auth := r.Header.Get("Authorization")
	if denial := ent.CheckLimit(resource, current); denial != nil {
		client.ReportUsage(r.Context(), auth, resource, current)
		entitlements.WriteDenial(w, denial)
		return false, noop
	}
	return true, func() { client.ReportUsage(r.Context(), auth, resource, current+1) }
}
