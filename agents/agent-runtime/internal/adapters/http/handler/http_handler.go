package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/agents"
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
		r.Get("/runs/{id}/history", h.runHistory)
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
	// Earlier IDs (sre_orchestrator) still work; runs are stored under the
	// agent's ID from its agent.yaml.
	agentType, ok := agents.Canonical(string(req.AgentType))
	if !ok {
		http.Error(w, "unknown agent_type", http.StatusBadRequest)
		return
	}
	def, _ := agentdefs.Lookup(string(agentType))

	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	clusterID := req.ClusterID
	targetNamespace := ""
	tenantID := ""

	if claims != nil && claims.UserType == "customer" {
		if !def.HasScope("tenant") {
			http.Error(w, "forbidden: this agent works on the platform only", http.StatusForbidden)
			return
		}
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
	} else if req.TargetNamespace != "" {
		// Staff and the platform's services may narrow their own run to one
		// target: the tools then read that target only, whatever the prompt
		// or the model asks for. Plimsoll does so for tenants' clusters.
		targetNamespace = req.TargetNamespace
		clusterID = req.TargetNamespace
	}

	run, err := h.svc.CreateRun(r.Context(), agentType, clusterID, targetNamespace, tenantID, req.Prompt, "manual")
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
		AgentType: canonicalOrRaw(q.Get("agent_type")),
		Status:    domain.RunStatus(q.Get("status")),
		ClusterID: q.Get("cluster_id"),
		TenantID:  callerTenantID(claims),
		Trigger:   q.Get("trigger"),
	}
	if filter.Trigger != "" && filter.Trigger != "auto" && filter.Trigger != "manual" {
		http.Error(w, "trigger must be auto or manual", http.StatusBadRequest)
		return
	}
	var err error
	if filter.Limit, err = queryInt(q.Get("limit")); err != nil {
		http.Error(w, "limit must be a whole number, 0 or more", http.StatusBadRequest)
		return
	}
	if filter.Offset, err = queryInt(q.Get("offset")); err != nil {
		http.Error(w, "offset must be a whole number, 0 or more", http.StatusBadRequest)
		return
	}
	runs, err := h.svc.ListRuns(r.Context(), filter)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

// queryInt reads an optional, non-negative query parameter; empty is 0.
func queryInt(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, 31)
	return int(n), err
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

func (h *Handler) runHistory(w http.ResponseWriter, r *http.Request) {
	claims, _ := authMiddleware.ClaimsFromContext(r.Context())
	id := chi.URLParam(r, "id")
	steps, err := h.svc.History(r.Context(), id, callerTenantID(claims))
	if errors.Is(err, services.ErrRunNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("run history", "run_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, steps)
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

	// A run that has already ended sends nothing more. Checked after
	// subscribing, so an ending in between isn't missed.
	if run, err := h.svc.GetRun(r.Context(), id, ""); err == nil && run.Status.Finished() {
		data, _ := json.Marshal(services.DoneEvent(run))
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
		return
	}
	// Send the headers now, so the viewer knows it is connected.
	flusher.Flush()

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

// canonicalOrRaw maps an earlier agent ID to the current one for filters; an
// unknown value is kept, so it simply matches nothing.
func canonicalOrRaw(v string) domain.AgentType {
	if id, ok := agents.Canonical(v); ok {
		return id
	}
	return domain.AgentType(v)
}
