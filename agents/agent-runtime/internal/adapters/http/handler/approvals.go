package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

func approver(r *http.Request) domain.Approver {
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	if claims == nil {
		return domain.Approver{Customer: true} // sees nothing
	}
	return domain.Approver{ID: claims.UserID, Customer: claims.UserType == "customer", TenantID: callerTenantID(claims)}
}

func (h *Handler) listApprovals(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	f := ports.ApprovalFilter{
		Status: domain.ApprovalStatus(r.URL.Query().Get("status")),
		RunID:  r.URL.Query().Get("run_id"),
		Limit:  limit,
	}
	list, err := h.approvals.ListApprovals(r.Context(), approver(r), f)
	if err != nil {
		slog.Error("list approvals", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []*domain.Approval{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *Handler) getApproval(w http.ResponseWriter, r *http.Request) {
	a, err := h.approvals.GetApproval(r.Context(), approver(r), chi.URLParam(r, "id"))
	if err != nil {
		approvalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

type decisionRequest struct {
	PayloadHash string `json:"payload_hash"` // the hash of the payload the approver reviewed
	Note        string `json:"note"`
}

func decode(r *http.Request) (decisionRequest, error) {
	var req decisionRequest
	err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16<<10)).Decode(&req)
	return req, err
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	req, err := decode(r)
	if err != nil || req.PayloadHash == "" {
		http.Error(w, "payload_hash of the reviewed payload is required", http.StatusBadRequest)
		return
	}
	a, err := h.approvals.Approve(r.Context(), approver(r), chi.URLParam(r, "id"), req.PayloadHash, req.Note)
	if err != nil {
		approvalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	req, _ := decode(r)
	a, err := h.approvals.Reject(r.Context(), approver(r), chi.URLParam(r, "id"), req.Note)
	if err != nil {
		approvalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func approvalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrApprovalNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, domain.ErrApprovalNotPending):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, domain.ErrApprovalHashMismatch):
		http.Error(w, err.Error()+"; reload it and review again", http.StatusConflict)
	case errors.Is(err, domain.ErrDeniedByPolicy):
		http.Error(w, err.Error(), http.StatusForbidden)
	default:
		slog.Error("approval decision", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
