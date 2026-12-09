package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/services"
)

type Handler struct {
	svc      *services.ActionService
	executor ports.KubernetesExecutor
}

func RegisterRoutes(r chi.Router, svc *services.ActionService, executor ports.KubernetesExecutor, jwtAuth *authMiddleware.JWTAuth) {
	h := &Handler{svc: svc, executor: executor}
	r.Get("/healthz", h.health)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Get("/actions", h.listActions)
		r.Get("/actions/pending", h.listPending)
		r.Get("/actions/{id}", h.getAction)
		// Queue decisions and node changes are platform-wide: staff only.
		// rollback stays open to any signed-in caller because agent-runtime
		// calls it for tenant runs (with the tenant's token), after its
		// policy gate and with the namespace pinned to the tenant's own.
		r.With(authMiddleware.RequireNonCustomer).Post("/actions/{id}/approve", h.approveAction)
		r.With(authMiddleware.RequireNonCustomer).Post("/actions/{id}/reject", h.rejectAction)
		r.With(authMiddleware.RequireNonCustomer).Post("/actions/drain", h.drainNode)
		r.Post("/actions/rollback", h.rollbackDeployment)
		r.With(authMiddleware.RequireNonCustomer).Post("/actions/uncordon", h.uncordonNode)
	})
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "action-agent"})
}

func (h *Handler) listActions(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	actions, err := h.svc.ListActions(r.Context(), clusterID, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(actions)
}

func (h *Handler) getAction(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	action, err := h.svc.GetAction(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if action == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(action)
}

func (h *Handler) listPending(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	pending, err := h.svc.ListPending(r.Context(), clusterID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pending)
}

func (h *Handler) approveAction(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.svc.ApproveAction(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "approved", "id": id})
}

func (h *Handler) rejectAction(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.svc.RejectAction(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "rejected", "id": id})
}

func (h *Handler) drainNode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NodeName string `json:"node_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.NodeName == "" {
		http.Error(w, "node_name required", http.StatusBadRequest)
		return
	}
	if dryRun(r) {
		h.plan(w, func(p ports.Planner) (any, error) { return p.PlanDrain(r.Context(), body.NodeName) })
		return
	}
	if err := h.executor.DrainNode(r.Context(), body.NodeName); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "drained", "node": body.NodeName})
}

func (h *Handler) rollbackDeployment(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Namespace      string `json:"namespace"`
		DeploymentName string `json:"deployment_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Namespace == "" || body.DeploymentName == "" {
		http.Error(w, "namespace and deployment_name required", http.StatusBadRequest)
		return
	}
	if dryRun(r) {
		h.plan(w, func(p ports.Planner) (any, error) {
			return p.PlanRollback(r.Context(), body.Namespace, body.DeploymentName)
		})
		return
	}
	if err := h.executor.RollbackDeployment(r.Context(), body.Namespace, body.DeploymentName); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "rolled_back", "deployment": body.DeploymentName})
}

func (h *Handler) uncordonNode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NodeName string `json:"node_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.NodeName == "" {
		http.Error(w, "node_name required", http.StatusBadRequest)
		return
	}
	if err := h.executor.UncordonNode(r.Context(), body.NodeName); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "uncordoned", "node": body.NodeName})
}

// dryRun reports ?dry_run=true: return what the action would do, change nothing.
func dryRun(r *http.Request) bool { return r.URL.Query().Get("dry_run") == "true" }

func (h *Handler) plan(w http.ResponseWriter, fn func(ports.Planner) (any, error)) {
	p, ok := h.executor.(ports.Planner)
	if !ok {
		http.Error(w, "dry run not supported", http.StatusNotImplemented)
		return
	}
	plan, err := fn(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(plan)
}
