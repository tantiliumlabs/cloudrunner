package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/services"
)

type Handler struct {
	provision *services.ProvisionService
}

func NewHandler(provision *services.ProvisionService) *Handler {
	return &Handler{provision: provision}
}

// RegisterRoutes attaches all routes. Every /api/v1 route is behind
// APIKeyAuth -- cluster-provisioner is trusted-caller-only (called by
// kubeopera-api on host-cluster-controller's behalf), never called
// directly from a browser, matching build-service's identical shape.
func RegisterRoutes(router chi.Router, provision *services.ProvisionService) {
	h := NewHandler(provision)

	router.Get("/health", h.HealthCheck)

	router.Route("/api/v1", func(r chi.Router) {
		r.Use(APIKeyAuth)
		r.Post("/provisions", h.StartProvision)
		r.Get("/provisions/{id}", h.GetProvision)
		r.Get("/provisions/{id}/logs", h.GetLogs)
		r.Get("/provisions/{id}/kubeconfig", h.GetKubeconfig)
	})
}

func (h *Handler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) StartProvision(w http.ResponseWriter, r *http.Request) {
	var req StartProvisionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if req.ClusterID == "" || req.Topology == "" || req.Region == "" || req.CredentialID == "" || req.TerraformEnvironment == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cluster_id, topology, region, credential_id, and terraform_environment are required"})
		return
	}
	topology := domain.Topology(req.Topology)
	if topology != domain.TopologyVanillaKubeadm && topology != domain.TopologyEKS {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "topology must be vanilla_kubeadm or eks"})
		return
	}

	provider := req.Provider
	if provider == "" {
		provider = "aws"
	}

	job, err := h.provision.Start(r.Context(), services.StartInput{
		ClusterID:            req.ClusterID,
		Topology:             topology,
		Provider:             provider,
		Region:               req.Region,
		NodeCount:            req.NodeCount,
		InstanceType:         req.InstanceType,
		KubernetesVersion:    req.KubernetesVersion,
		CredentialID:         req.CredentialID,
		TerraformEnvironment: req.TerraformEnvironment,
		ControlPlaneCount:    req.ControlPlaneCount,
	})
	if err != nil {
		slog.Error("start provision failed", "error", err, "cluster_id", req.ClusterID)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to start provisioning"})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (h *Handler) GetProvision(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	job, err := h.provision.GetStatus(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "provision job not found"})
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (h *Handler) GetLogs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	logs, err := h.provision.GetLogs(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "provision job not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": logs})
}

// GetKubeconfig returns the real kubeconfig content, fetched fresh from the
// job's outputs Secret -- never persisted, only ever returned in this one
// response. 409, not 404, when the job exists but hasn't succeeded yet (a
// caller polling GetProvision already knows the difference).
func (h *Handler) GetKubeconfig(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	kubeconfig, err := h.provision.GetKubeconfig(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"kubeconfig": kubeconfig})
}

func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
