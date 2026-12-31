package handlers

import (
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

// platformTenantID is cicd-gateway's reserved tenant for the platform's own
// pipelines: one per component, declared in each repository's
// .kubeopera/pipelines.yaml and synced by cicd-gateway on push.
const platformTenantID = "platform"

// isPlatformScope reports whether a super_admin asked to act on the
// platform's own pipelines (?scope=platform). Anyone else's scope is
// ignored: their tenant is always the JWT's.
func isPlatformScope(r *http.Request) bool {
	return middleware.GetUserType(r.Context()) == "super_admin" &&
		strings.TrimSpace(r.URL.Query().Get("scope")) == "platform"
}

// pipelineTenantID is the tenant a pipeline request acts for.
func pipelineTenantID(r *http.Request) string {
	if isPlatformScope(r) {
		return platformTenantID
	}
	return middleware.GetTenantID(r.Context())
}

// refusePlatformDefinitionChange answers a create, update or delete of a
// platform pipeline: those come only from .kubeopera/pipelines.yaml (an
// API edit would be overwritten by the next sync). Returns true if it did.
func (h *PipelineHandler) refusePlatformDefinitionChange(w http.ResponseWriter, r *http.Request) bool {
	if !isPlatformScope(r) {
		return false
	}
	h.sendError(w, r, http.StatusForbidden,
		"platform pipelines are defined in each repository's .kubeopera/pipelines.yaml; change that file instead")
	return true
}
