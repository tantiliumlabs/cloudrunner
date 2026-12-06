package handler

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/services"
)

type Handler struct {
	build   *services.BuildService
	webhook *services.WebhookService
}

func NewHandler(build *services.BuildService, webhook *services.WebhookService) *Handler {
	return &Handler{build: build, webhook: webhook}
}

// RegisterRoutes attaches all routes to router. The /api/v1/builds* and
// /api/v1/build-configs* routes are behind APIKeyAuth -- this service is
// trusted-caller-only for those, matching cicd-gateway's internal-CRUD
// group (kubeopera-api resolves tenant_id from the caller's JWT and
// asserts it explicitly; build-service itself never trusts a
// client-supplied tenant_id). /webhook/* is deliberately public, verified
// via HMAC/token instead -- mirrors cicd-gateway's route shape exactly.
func RegisterRoutes(router chi.Router, build *services.BuildService, webhook *services.WebhookService, runs *services.PipelineRunService) {
	h := NewHandler(build, webhook)

	// engine=argo pipeline runs -- registered before the /api/v1 subrouter
	// below so their own (fail-closed) auth applies; see
	// pipeline_run_handler.go.
	registerPipelineRunRoutes(router, runs)

	router.Get("/health", h.HealthCheck)
	router.Post("/webhook/github", h.GitHubWebhook)
	router.Post("/webhook/gitlab", h.GitLabWebhook)

	router.Route("/api/v1", func(r chi.Router) {
		r.Use(APIKeyAuth)
		r.Post("/builds", h.CreateBuild)
		r.Get("/builds", h.ListBuilds)
		r.Get("/builds/{id}", h.GetBuild)
		r.Get("/builds/{id}/logs", h.GetLogs)

		r.Post("/build-configs", h.CreateBuildConfig)
		r.Get("/build-configs", h.ListBuildConfigs)
		r.Delete("/build-configs/{id}", h.DeleteBuildConfig)
		r.Post("/build-configs/{id}/trigger", h.TriggerBuildConfig)
	})
}

func (h *Handler) GitHubWebhook(w http.ResponseWriter, r *http.Request) {
	sig := r.Header.Get("X-Hub-Signature-256")
	body, err := readBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "read body failed"})
		return
	}
	if err := h.webhook.HandleGitHub(r.Context(), sig, r.Header.Get("Content-Type"), body); err != nil {
		slog.Error("github webhook error", "error", err)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) GitLabWebhook(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Gitlab-Token")
	body, err := readBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "read body failed"})
		return
	}
	if err := h.webhook.HandleGitLab(r.Context(), token, r.Header.Get("Content-Type"), body); err != nil {
		slog.Error("gitlab webhook error", "error", err)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) CreateBuildConfig(w http.ResponseWriter, r *http.Request) {
	var req CreateBuildConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if req.TenantID == "" || req.AppID == "" || req.Repository == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "tenant_id, app_id, and repository are required"})
		return
	}
	cfg, err := h.build.RegisterBuildConfig(r.Context(), req.TenantID, req.AppID, req.CloudSpaceID, req.Repository, req.Branch, req.DockerfilePath, req.BuildContext, req.GitToken, req.PipelineID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to register build config -- a config for this repository+branch may already exist"})
		return
	}
	writeJSON(w, http.StatusCreated, BuildConfigResponse{BuildConfig: cfg, HasGitCredentials: cfg.HasGitCredentials()})
}

// TriggerBuildConfig is a manual "Build Now" action -- launches a build
// from a registered config the same way a webhook-triggered rebuild
// would (reusing its stored repository/branch/dockerfile/build-context
// and persistent git credential), without waiting for an actual push.
func (h *Handler) TriggerBuildConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	id := chi.URLParam(r, "id")
	b, err := h.build.TriggerBuildConfig(r.Context(), tenantID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "build config not found"})
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (h *Handler) ListBuildConfigs(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	configs, err := h.build.ListBuildConfigs(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to list build configs"})
		return
	}
	out := make([]BuildConfigResponse, len(configs))
	for i, c := range configs {
		out[i] = BuildConfigResponse{BuildConfig: c, HasGitCredentials: c.HasGitCredentials()}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"build_configs": out, "count": len(out)})
}

func (h *Handler) DeleteBuildConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	id := chi.URLParam(r, "id")
	if err := h.build.DeleteBuildConfig(r.Context(), tenantID, id); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to delete build config"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func readBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, 1<<20))
}

func (h *Handler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) CreateBuild(w http.ResponseWriter, r *http.Request) {
	var req CreateBuildRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if req.TenantID == "" || req.AppID == "" || req.Repository == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "tenant_id, app_id, and repository are required"})
		return
	}

	b, err := h.build.CreateBuild(r.Context(), req.TenantID, req.AppID, req.CloudSpaceID, req.Repository, req.Branch, req.Commit, req.DockerfilePath, req.BuildContext, req.GitToken, req.PipelineID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create build"})
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (h *Handler) GetBuild(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	id := chi.URLParam(r, "id")
	b, err := h.build.GetBuild(r.Context(), tenantID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "build not found"})
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *Handler) ListBuilds(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	appID := r.URL.Query().Get("app_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	builds, err := h.build.ListBuilds(r.Context(), tenantID, appID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to list builds"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"builds": builds, "count": len(builds)})
}

func (h *Handler) GetLogs(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	id := chi.URLParam(r, "id")
	logs, err := h.build.GetLogs(r.Context(), tenantID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "logs not available"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": logs})
}

func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
