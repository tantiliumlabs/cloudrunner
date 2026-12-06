package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// Incident fixes. These run inside the ownIncident group, and on top of it
// a customer may only act on an incident recorded as their tenant's: a fix
// changes a running app, so "no tenant recorded" is never good enough.

func (h *Handler) fixIncident(w http.ResponseWriter, r *http.Request) *domain.Incident {
	inc, err := h.incidentSvc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "incident not found")
		return nil
	}
	if authmiddleware.GetUserType(r.Context()) == "customer" && inc.TenantID != authmiddleware.GetTenantID(r.Context()) {
		writeError(w, http.StatusNotFound, "incident not found")
		return nil
	}
	return inc
}

func actorFrom(r *http.Request) ports.Actor {
	return ports.Actor{ID: authmiddleware.GetUserID(r.Context()), Email: authmiddleware.GetEmail(r.Context())}
}

func (h *Handler) listRemediations(w http.ResponseWriter, r *http.Request) {
	inc := h.fixIncident(w, r)
	if inc == nil {
		return
	}
	fixes, err := h.fixes.List(r.Context(), inc)
	if err != nil {
		writeError(w, http.StatusBadGateway, "couldn't work out fixes right now")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"remediations": fixes})
}

func (h *Handler) approveRemediation(w http.ResponseWriter, r *http.Request) {
	inc := h.fixIncident(w, r)
	if inc == nil {
		return
	}
	var body struct {
		Edits *services.Edits `json:"edits"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	rm, err := h.fixes.Approve(r.Context(), inc, chi.URLParam(r, "rid"), actorFrom(r), body.Edits)
	h.writeFix(w, rm, err)
}

func (h *Handler) rejectRemediation(w http.ResponseWriter, r *http.Request) {
	inc := h.fixIncident(w, r)
	if inc == nil {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rm, err := h.fixes.Reject(r.Context(), inc, chi.URLParam(r, "rid"), actorFrom(r), body.Reason)
	h.writeFix(w, rm, err)
}

func (h *Handler) undoRemediation(w http.ResponseWriter, r *http.Request) {
	inc := h.fixIncident(w, r)
	if inc == nil {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rm, err := h.fixes.Undo(r.Context(), inc, chi.URLParam(r, "rid"), actorFrom(r), body.Reason)
	h.writeFix(w, rm, err)
}

func (h *Handler) writeFix(w http.ResponseWriter, rm *domain.Remediation, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rm)
	case errors.Is(err, services.ErrRemediationNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, services.ErrRemediationState):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, services.ErrInvalidEdit):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, services.ErrApplyFailed):
		// The fix (now failed) goes back too, so the page can show it.
		writeJSON(w, http.StatusBadGateway, map[string]interface{}{"error": err.Error(), "remediation": rm})
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
