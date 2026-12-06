package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/services"
)

type Handler struct {
	scaffold *services.ScaffoldService
}

func NewHandler(scaffold *services.ScaffoldService) *Handler {
	return &Handler{scaffold: scaffold}
}

// RegisterRoutes attaches all routes. Every /api/v1 route is behind
// APIKeyAuth, matching cluster-provisioner's identical shape.
func RegisterRoutes(router chi.Router, scaffold *services.ScaffoldService) {
	h := NewHandler(scaffold)

	router.Get("/health", h.HealthCheck)

	router.Route("/api/v1", func(r chi.Router) {
		r.Use(APIKeyAuth)
		r.Post("/scaffolds", h.StartScaffold)
		r.Get("/scaffolds/{id}", h.GetScaffold)
		r.Get("/scaffolds/{id}/logs", h.GetLogs)
	})
}

func (h *Handler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) StartScaffold(w http.ResponseWriter, r *http.Request) {
	var req StartScaffoldRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if req.ClusterID == "" || req.Slug == "" || req.Domain == "" || req.TargetKubeconfigSecretRef == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cluster_id, slug, domain, and target_kubeconfig_secret_ref are required"})
		return
	}

	job, err := h.scaffold.Start(r.Context(), services.StartInput{
		ClusterID:                 req.ClusterID,
		Slug:                      req.Slug,
		Domain:                    req.Domain,
		Region:                    req.Region,
		TargetKubeconfigSecretRef: req.TargetKubeconfigSecretRef,
		GitRepoURL:                req.GitRepoURL,
		GitCredentialSecretRef:    req.GitCredentialSecretRef,
		GitBranch:                 req.GitBranch,
		RegistryPullSecretRef:     req.RegistryPullSecretRef,
	})
	if err != nil {
		slog.Error("start scaffold failed", "error", err, "cluster_id", req.ClusterID)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to start scaffold"})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (h *Handler) GetScaffold(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	job, err := h.scaffold.GetStatus(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "scaffold job not found"})
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (h *Handler) GetLogs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	logs, err := h.scaffold.GetLogs(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "scaffold job not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": logs})
}

func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
