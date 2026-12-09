package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/tenants"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

type Handler struct {
	svc       *services.RunService
	tenants   *tenants.Client
	chatter   ports.Chatter
	approvals ports.Approvals
	usage     ports.UsageRepository
	limits    UsageLimits
	// Staff-set spend caps (spend_limits.go).
	spendLimits ports.SpendLimitRepository
	limitCache  *usage.Limits

	// Internal metering for the platform's other services (internal_usage.go).
	internalKey string
	recorder    UsageRecorder
	budget      BudgetChecker
	// Automatic runs for anomalies (anomalies.go).
	anomalies AnomalyHandler
}

func New(svc *services.RunService, tenantsClient *tenants.Client, chatter ports.Chatter, approvals ports.Approvals) *Handler {
	return &Handler{svc: svc, tenants: tenantsClient, chatter: chatter, approvals: approvals}
}

// callerTenantID returns the tenant identity to enforce for a customer
// caller, or "" for a super_admin (unrestricted) or unauthenticated
// context. Prefers claims.TenantID; falls back to UserID since not every
// customer JWT carries a populated tenant_id claim.
func callerTenantID(claims *authMiddleware.Claims) string {
	if claims == nil || claims.UserType != "customer" {
		return ""
	}
	if claims.TenantID != "" {
		return claims.TenantID
	}
	return claims.UserID
}

func RegisterRoutes(r chi.Router, h *Handler, jwtAuth *authMiddleware.JWTAuth) {
	r.Get("/healthz", h.healthz)
	// Service-to-service metering: its own key, not a user's JWT.
	h.registerInternalUsage(r)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Post("/runs", h.createRun)
		r.Get("/runs", h.listRuns)
		r.Get("/runs/{id}", h.getRun)
		r.Get("/runs/{id}/stream", h.streamRun)
		r.Get("/runs/{id}/tool-calls", h.listToolCalls)
		r.Post("/chat", h.chat)
		if h.approvals != nil {
			r.Get("/approvals", h.listApprovals)
			r.Get("/approvals/{id}", h.getApproval)
			r.Post("/approvals/{id}/approve", h.approve)
			r.Post("/approvals/{id}/reject", h.reject)
		}
		if h.usage != nil {
			r.Get("/usage", h.usageReport)
		}
		if h.spendLimits != nil {
			r.Get("/usage/limits", h.listSpendLimits)
			r.Put("/usage/limits/{scope}", h.putSpendLimit)
			r.Delete("/usage/limits/{scope}", h.deleteSpendLimit)
		}
	})
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) createRun(w http.ResponseWriter, r *http.Request) {
	var req CreateRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.AgentType == "" || req.Prompt == "" {
		http.Error(w, "agent_type and prompt are required", http.StatusBadRequest)
		return
	}

	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	clusterID := req.ClusterID
	targetNamespace := ""
	tenantID := ""

	if claims != nil && claims.UserType == "customer" {
		if req.TargetNamespace == "" {
			http.Error(w, "target_namespace is required", http.StatusBadRequest)
			return
		}
		if h.tenants == nil || !h.tenants.Configured() {
			http.Error(w, "tenant discovery not configured", http.StatusServiceUnavailable)
			return
		}
		allowed, err := h.tenants.AllowedNamespaces(r.Context(), r.Header.Get("Authorization"))
		if err != nil {
			slog.Error("resolve tenant namespaces", "err", err)
			http.Error(w, "failed to verify vCluster ownership", http.StatusBadGateway)
			return
		}
		if !allowed[req.TargetNamespace] {
			http.Error(w, "forbidden: not your vCluster", http.StatusForbidden)
			return
		}
		targetNamespace = req.TargetNamespace
		clusterID = req.TargetNamespace
		tenantID = callerTenantID(claims)
	}

	run, err := h.svc.CreateRun(r.Context(), req.AgentType, clusterID, targetNamespace, tenantID, req.Prompt, "manual")
	if err != nil {
		slog.Error("create run", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, CreateRunResponse{
		RunID:     run.ID,
		Status:    string(run.Status),
		StreamURL: fmt.Sprintf("/api/v1/runs/%s/stream", run.ID),
	})
}

func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	filter := ports.RunFilter{
		AgentType: domain.AgentType(q.Get("agent_type")),
		Status:    domain.RunStatus(q.Get("status")),
		ClusterID: q.Get("cluster_id"),
		TenantID:  callerTenantID(claims),
		Trigger:   q.Get("trigger"),
	}
	if filter.Trigger != "" && filter.Trigger != "auto" && filter.Trigger != "manual" {
		http.Error(w, "trigger must be auto or manual", http.StatusBadRequest)
		return
	}
	runs, err := h.svc.ListRuns(r.Context(), filter)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	run, err := h.svc.GetRun(r.Context(), id, callerTenantID(claims))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) listToolCalls(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	callerTenant := callerTenantID(claims)

	// For a restricted caller, ownership must be checked first -- a run
	// that doesn't exist and a run that isn't the caller's own must look
	// identical (404), same reasoning as getRun.
	if callerTenant != "" {
		if _, err := h.svc.GetRun(r.Context(), id, callerTenant); err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}

	tcs, err := h.svc.ListToolCalls(r.Context(), id, "")
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, tcs)
}

func (h *Handler) streamRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	if callerTenant := callerTenantID(claims); callerTenant != "" {
		if _, err := h.svc.GetRun(r.Context(), id, callerTenant); err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	ch := h.svc.Subscribe(id)
	defer h.svc.Unsubscribe(id, ch)

	for {
		select {
		case event, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(event)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
			if event.Type == "done" || event.Type == "error" {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
