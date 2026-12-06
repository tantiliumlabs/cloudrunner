package handler

import (
	"net/http"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
)

// getIncidentReport counts one cloudspace's app incidents between from and
// to (RFC 3339). A customer only ever sees their own tenant's; a platform
// admin names the tenant.
func (h *Handler) getIncidentReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, errFrom := time.Parse(time.RFC3339, q.Get("from"))
	to, errTo := time.Parse(time.RFC3339, q.Get("to"))
	cloudSpaceID := q.Get("cloud_space_id")
	if errFrom != nil || errTo != nil || cloudSpaceID == "" || !from.Before(to) {
		writeError(w, http.StatusBadRequest, "cloud_space_id, from and to (RFC 3339) are required")
		return
	}
	tenantID := q.Get("tenant_id")
	if authmiddleware.GetUserType(r.Context()) == "customer" {
		tenantID = authmiddleware.GetTenantID(r.Context())
	}
	if tenantID == "" {
		writeError(w, http.StatusBadRequest, "tenant_id is required")
		return
	}
	counts, err := h.reports.CountAppIncidents(r.Context(), tenantID, cloudSpaceID, from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "couldn't count incidents")
		return
	}
	writeJSON(w, http.StatusOK, counts)
}
