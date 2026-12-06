package handler

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/services"
)

// engine=argo pipeline runs. Two trust boundaries:
//
//   - /api/v1/pipeline-runs*, /api/v1/pipelines/{id}/git-credentials --
//     platform callers only (cicd-gateway starts/controls runs,
//     kubeopera-api stores git tokens and reads logs), behind
//     RequireAPIKey, which unlike APIKeyAuth fails closed: these routes
//     start workloads on the host cluster.
//   - /internal/ci/runs/{runId}/environments/{pos}/* -- the deploy step's
//     pod, authenticated with its run's own token (RunTokenAuth). It names
//     only a run and an environment position; what gets deployed where
//     comes from the run's frozen spec.
type pipelineRunHandler struct {
	runs *services.PipelineRunService
}

func registerPipelineRunRoutes(router chi.Router, runs *services.PipelineRunService) {
	if runs == nil {
		return
	}
	h := &pipelineRunHandler{runs: runs}

	router.Group(func(r chi.Router) {
		r.Use(RequireAPIKey)
		r.Post("/api/v1/pipeline-runs", h.Start)
		r.Post("/api/v1/pipeline-runs/{runId}/resume", h.Resume)
		r.Post("/api/v1/pipeline-runs/{runId}/stop", h.Stop)
		r.Post("/api/v1/pipeline-runs/{runId}/cancel", h.Cancel)
		r.Get("/api/v1/pipeline-runs/{runId}/stages/{stage}/logs", h.StageLogs)
		r.Put("/api/v1/pipelines/{id}/git-credentials", h.StoreGitCredentials)
		r.Delete("/api/v1/pipelines/{id}/git-credentials", h.DeleteGitCredentials)
	})

	router.Group(func(r chi.Router) {
		r.Use(RunTokenAuth(runs))
		r.Post("/internal/ci/runs/{runId}/environments/{pos}/deploy", h.Deploy)
		r.Get("/internal/ci/runs/{runId}/environments/{pos}/deploy-status", h.DeployStatus)
	})
}

// RequireAPIKey is APIKeyAuth without the "no key configured = open"
// fallback.
func RequireAPIKey(next http.Handler) http.Handler {
	key := strings.TrimSpace(os.Getenv("API_KEY"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get("X-Api-Key")
		if provided == "" {
			provided = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		if key == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(key)) != 1 {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RunTokenAuth checks the bearer token against the {runId} run's own.
func RunTokenAuth(runs *services.PipelineRunService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if err := runs.VerifyRunToken(r.Context(), chi.URLParam(r, "runId"), token); err != nil {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeRunError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, services.ErrRunNotFound):
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrRunFinished):
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrInvalidRun):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrNotConfigured):
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: err.Error()})
	default:
		slog.Error(fallback, "error", err)
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: fallback + ": " + err.Error()})
	}
}

func decode(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return false
	}
	return true
}

func (h *pipelineRunHandler) Start(w http.ResponseWriter, r *http.Request) {
	var req services.StartRunRequest
	if !decode(w, r, &req) {
		return
	}
	if err := h.runs.Start(r.Context(), req); err != nil {
		writeRunError(w, err, "failed to start run")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *pipelineRunHandler) Resume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Environment string `json:"environment"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := h.runs.Resume(r.Context(), chi.URLParam(r, "runId"), req.Environment); err != nil {
		writeRunError(w, err, "failed to resume run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineRunHandler) Stop(w http.ResponseWriter, r *http.Request) {
	if err := h.runs.Stop(r.Context(), chi.URLParam(r, "runId")); err != nil {
		writeRunError(w, err, "failed to stop run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineRunHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	if err := h.runs.Cancel(r.Context(), chi.URLParam(r, "runId")); err != nil {
		writeRunError(w, err, "failed to cancel run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineRunHandler) StageLogs(w http.ResponseWriter, r *http.Request) {
	logs, err := h.runs.StageLogs(r.Context(), r.URL.Query().Get("tenant_id"), chi.URLParam(r, "runId"), chi.URLParam(r, "stage"))
	if err != nil {
		writeRunError(w, err, "failed to read logs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": logs})
}

func (h *pipelineRunHandler) StoreGitCredentials(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID string `json:"tenant_id"`
		GitToken string `json:"git_token"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := h.runs.StoreGitCredentials(r.Context(), req.TenantID, chi.URLParam(r, "id"), req.GitToken); err != nil {
		writeRunError(w, err, "failed to store git credentials")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *pipelineRunHandler) DeleteGitCredentials(w http.ResponseWriter, r *http.Request) {
	if err := h.runs.DeleteGitCredentials(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeRunError(w, err, "failed to delete git credentials")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Deploy -- callback contract with the WorkflowTemplate's deploy step:
// 2xx accepted, 409 retry later, anything else fails the step (5xx and
// network errors are retried by the step).
func (h *pipelineRunHandler) Deploy(w http.ResponseWriter, r *http.Request) {
	pos, err := strconv.Atoi(chi.URLParam(r, "pos"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid environment position"})
		return
	}
	image, err := h.runs.DeployEnvironment(r.Context(), chi.URLParam(r, "runId"), pos)
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]string{"image": image})
	case errors.Is(err, ports.ErrAppNotReady):
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, ports.ErrAppNotFound):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: "the environment's app no longer exists"})
	case errors.Is(err, services.ErrRunNotFound), errors.Is(err, services.ErrNotConfigured):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
	default:
		slog.Error("pipeline deploy", "run_id", chi.URLParam(r, "runId"), "position", pos, "error", err)
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: err.Error()})
	}
}

// DeployStatus -- 200 rolled out, 202 in progress, 409 superseded by a
// newer image, 422 failed.
func (h *pipelineRunHandler) DeployStatus(w http.ResponseWriter, r *http.Request) {
	pos, err := strconv.Atoi(chi.URLParam(r, "pos"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid environment position"})
		return
	}
	rollout, err := h.runs.DeployStatus(r.Context(), chi.URLParam(r, "runId"), pos)
	switch {
	case err == nil:
	case errors.Is(err, ports.ErrAppNotFound), errors.Is(err, services.ErrRunNotFound), errors.Is(err, services.ErrInvalidRun), errors.Is(err, services.ErrNotConfigured):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
		return
	default:
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: err.Error()})
		return
	}
	status := http.StatusAccepted
	switch rollout.Phase {
	case "ready":
		status = http.StatusOK
	case "failed":
		status = http.StatusUnprocessableEntity
	case "superseded":
		status = http.StatusConflict
	}
	writeJSON(w, status, rollout)
}
