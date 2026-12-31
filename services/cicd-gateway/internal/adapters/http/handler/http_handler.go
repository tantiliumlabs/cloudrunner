package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/services"
)

// Handler holds references to the service layer.
type Handler struct {
	pipeline *services.PipelineService
	webhook  *services.WebhookService
	runs     *services.RunService
}

// NewHandler creates an HTTP handler.
func NewHandler(pipeline *services.PipelineService, webhook *services.WebhookService, runs *services.RunService) *Handler {
	return &Handler{pipeline: pipeline, webhook: webhook, runs: runs}
}

// RegisterRoutes attaches all routes to router.
func RegisterRoutes(router chi.Router, pipeline *services.PipelineService, webhook *services.WebhookService, runs *services.RunService) {
	h := NewHandler(pipeline, webhook, runs)

	router.Get("/health", h.HealthCheck)

	// Webhook receivers — no auth, validated via HMAC / token
	router.Post("/webhook/github", h.GitHubWebhook)
	router.Post("/webhook/gitlab", h.GitLabWebhook)

	router.Route("/api/v1", func(r chi.Router) {
		// Tenant-scoped CRUD -- trusted-caller-only (kubeopera-api, which
		// has already resolved the tenant from the request's own JWT).
		// Never called directly from a browser.
		r.Group(func(r chi.Router) {
			r.Use(APIKeyAuth)

			r.Post("/pipelines", h.CreatePipeline)
			r.Get("/pipelines", h.ListPipelines)
			r.Get("/pipelines/{id}", h.GetPipeline)
			r.Patch("/pipelines/{id}", h.UpdatePipeline)
			r.Delete("/pipelines/{id}", h.DeletePipeline)
			r.Get("/pipelines/{id}/runs", h.ListRuns)
			r.Get("/runs/{runId}", h.GetRun)
			r.Get("/tenants/{tenantId}/runs/summary", h.TenantRunSummary)

			// engine=argo run control (tenant + actor asserted by
			// kubeopera-api from the caller's JWT).
			r.Post("/pipelines/{id}/trigger", h.TriggerRun)
			r.Post("/runs/{runId}/cancel", h.CancelRun)
			r.Post("/runs/{runId}/environments/{env}/approve", h.ApproveEnvironment)
			r.Post("/runs/{runId}/environments/{env}/reject", h.RejectEnvironment)
		})

		// Reporting -- a tenant's own external CI, authenticated with the
		// per-pipeline report token handed back once at CreatePipeline. No
		// KubeOpera session/tenant identity involved.
		r.Group(func(r chi.Router) {
			r.Use(PipelineTokenAuthByPipelineID(pipeline))
			r.Post("/pipelines/{id}/runs", h.CreateRunForPipeline)
			r.Get("/pipelines/{id}/runs/find", h.FindRunByCommit)
			r.Get("/pipelines/{id}/runs/summary", h.PipelineRunSummary)
		})
		r.With(PipelineTokenAuthByRunID(pipeline)).Patch("/runs/{runId}", h.UpdateRun)
	})
}

// ─── Handlers ─────────────────────────────────────────────────────────────────

func (h *Handler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// webhookWork bounds the work a delivery starts. It runs on a context
// detached from the request: GitHub gives up on a delivery after 10 seconds
// and closes the connection, and a push that syncs many pipelines takes
// longer than that. Work tied to the request would be cancelled halfway,
// leaving runs queued that never start.
const webhookWork = 5 * time.Minute

func webhookContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), webhookWork)
}

func (h *Handler) GitHubWebhook(w http.ResponseWriter, r *http.Request) {
	sig := r.Header.Get("X-Hub-Signature-256")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "read body failed"})
		return
	}
	ctx, cancel := webhookContext(r)
	defer cancel()
	if err := h.webhook.HandleGitHub(ctx, r.Header.Get("X-GitHub-Event"), sig, r.Header.Get("Content-Type"), body); err != nil {
		slog.Error("github webhook error", "error", err)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) GitLabWebhook(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Gitlab-Token")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "read body failed"})
		return
	}
	ctx, cancel := webhookContext(r)
	defer cancel()
	if err := h.webhook.HandleGitLab(ctx, token, r.Header.Get("Content-Type"), body); err != nil {
		slog.Error("gitlab webhook error", "error", err)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) CreatePipeline(w http.ResponseWriter, r *http.Request) {
	var req CreatePipelineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if req.TenantID == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "tenant_id is required"})
		return
	}
	p := &domain.Pipeline{
		ClusterID:         req.ClusterID,
		Name:              req.Name,
		Repository:        req.Repository,
		Branch:            req.Branch,
		Provider:          req.Provider,
		TriggerEvents:     req.TriggerEvents,
		Engine:            req.Engine,
		Branches:          req.Branches,
		Paths:             req.Paths,
		DockerfilePath:    req.DockerfilePath,
		BuildContext:      req.BuildContext,
		TestImage:         req.TestImage,
		TestCommand:       req.TestCommand,
		ScanSeverity:      req.ScanSeverity,
		ScanIgnoreUnfixed: req.ScanIgnoreUnfixed == nil || *req.ScanIgnoreUnfixed,
		SignImage:         req.SignImage,
		Environments:      req.Environments,
	}
	if p.TriggerEvents == nil {
		p.TriggerEvents = []string{"push"}
	}
	created, err := h.pipeline.CreatePipeline(r.Context(), req.TenantID, p)
	if err != nil {
		slog.Error("create pipeline", "error", err)
		writeServiceError(w, err, "failed to create pipeline")
		return
	}
	writeJSON(w, http.StatusCreated, CreatePipelineResponse{
		Pipeline:      created.Pipeline,
		ReportToken:   created.ReportToken,
		WebhookSecret: created.WebhookSecret,
	})
}

func (h *Handler) GetPipeline(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tenantID := r.URL.Query().Get("tenant_id")
	p, err := h.pipeline.GetPipeline(r.Context(), tenantID, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pipeline not found"})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) ListPipelines(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	clusterID := r.URL.Query().Get("cluster_id")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if r.URL.Query().Get("include") == "latest_run" {
		withRuns, err := h.pipeline.ListPipelinesWithLatestRun(r.Context(), tenantID, clusterID, page, limit)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to list pipelines"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"pipelines": withRuns, "count": len(withRuns)})
		return
	}
	pipelines, err := h.pipeline.ListPipelines(r.Context(), tenantID, clusterID, page, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to list pipelines"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"pipelines": pipelines, "count": len(pipelines)})
}

func (h *Handler) UpdatePipeline(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req UpdatePipelineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	p, err := h.pipeline.UpdatePipeline(r.Context(), req.TenantID, id, services.PipelineChanges{
		Name:              req.Name,
		Repository:        req.Repository,
		Branch:            req.Branch,
		Provider:          req.Provider,
		Branches:          req.Branches,
		Paths:             req.Paths,
		TriggerEvents:     req.TriggerEvents,
		DockerfilePath:    req.DockerfilePath,
		BuildContext:      req.BuildContext,
		TestImage:         req.TestImage,
		TestCommand:       req.TestCommand,
		ScanSeverity:      req.ScanSeverity,
		ScanIgnoreUnfixed: req.ScanIgnoreUnfixed,
		SignImage:         req.SignImage,
		Environments:      req.Environments,
	})
	if err != nil {
		writeServiceError(w, err, "failed to update pipeline")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) DeletePipeline(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tenantID := r.URL.Query().Get("tenant_id")
	if err := h.pipeline.DeletePipeline(r.Context(), tenantID, id); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to delete pipeline"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CreateRunForPipeline lets a tenant's own CI create and own a run
// directly (POST .../pipelines/{id}/runs), rather than relying on the
// push webhook to auto-create one. Auth: PipelineTokenAuthByPipelineID,
// which already resolved and stashed the pipeline in context.
func (h *Handler) CreateRunForPipeline(w http.ResponseWriter, r *http.Request) {
	p := pipelineFromContext(r.Context())
	var req CreateRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	run, err := h.pipeline.CreateRunForPipeline(r.Context(), p, req.Commit, req.Branch, req.Author, req.Message, req.TriggerType)
	if err != nil {
		slog.Error("create run for pipeline", "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create run"})
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

// FindRunByCommit lets a tenant's own CI correlate with a run the push
// webhook already auto-created for this commit (GET
// .../pipelines/{id}/runs/find?commit=<sha>), instead of creating a
// duplicate. 404 (not an error body with count:0) when none exists yet,
// since the caller branches on that to decide whether to fall back to
// CreateRunForPipeline.
func (h *Handler) FindRunByCommit(w http.ResponseWriter, r *http.Request) {
	p := pipelineFromContext(r.Context())
	commit := r.URL.Query().Get("commit")
	if commit == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "commit query param is required"})
		return
	}
	run, err := h.pipeline.FindRunByCommit(r.Context(), p.ID, commit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to look up run"})
		return
	}
	if run == nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "no run found for that commit"})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) ListRuns(w http.ResponseWriter, r *http.Request) {
	pipelineID := chi.URLParam(r, "id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.pipeline.ListRunsByPipeline(r.Context(), pipelineID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to list runs"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"runs": runs, "count": len(runs)})
}

// GetRun returns one run (stages + approval history), scoped to tenant_id
// -- empty means a platform-admin caller, any tenant.
func (h *Handler) GetRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "runId")
	run, _, err := h.runs.GetRun(r.Context(), r.URL.Query().Get("tenant_id"), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "run not found"})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func decodeActor(w http.ResponseWriter, r *http.Request) (*ActorRequest, bool) {
	var req ActorRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return nil, false
	}
	return &req, true
}

func (a *ActorRequest) actor() services.Actor {
	return services.Actor{UserID: a.ActorUserID, Email: a.ActorEmail}
}

// TriggerRun: POST /pipelines/{id}/trigger -- a manual run of an argo
// pipeline (head of branch, or a specific commit).
func (h *Handler) TriggerRun(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeActor(w, r)
	if !ok {
		return
	}
	run, err := h.runs.TriggerRun(r.Context(), req.TenantID, chi.URLParam(r, "id"), req.Branch, req.Commit, req.actor())
	if err != nil {
		writeServiceError(w, err, "failed to start run")
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func (h *Handler) ApproveEnvironment(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeActor(w, r)
	if !ok {
		return
	}
	if err := h.runs.Approve(r.Context(), req.TenantID, chi.URLParam(r, "runId"), chi.URLParam(r, "env"), req.actor(), req.Comment); err != nil {
		writeServiceError(w, err, "failed to approve")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) RejectEnvironment(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeActor(w, r)
	if !ok {
		return
	}
	if err := h.runs.Reject(r.Context(), req.TenantID, chi.URLParam(r, "runId"), chi.URLParam(r, "env"), req.actor(), req.Comment); err != nil {
		writeServiceError(w, err, "failed to reject")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) CancelRun(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeActor(w, r)
	if !ok {
		return
	}
	if err := h.runs.Cancel(r.Context(), req.TenantID, chi.URLParam(r, "runId"), req.actor()); err != nil {
		writeServiceError(w, err, "failed to cancel run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) UpdateRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "runId")
	var req UpdateRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON"})
		return
	}
	if err := h.pipeline.UpdateRun(r.Context(), id, domain.RunUpdate{
		Status:       req.Status,
		Stages:       req.Stages,
		Commit:       req.Commit,
		Author:       req.Author,
		Message:      req.Message,
		WorkflowName: req.WorkflowName,
		ImageRef:     req.ImageRef,
		ImageDigest:  req.ImageDigest,
		StatusReason: req.StatusReason,
		FinishedAt:   req.FinishedAt,
	}); err != nil {
		writeServiceError(w, err, "failed to update run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) TenantRunSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantId")
	summary, err := h.pipeline.GetTenantRunSummary(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to get summary"})
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// PipelineRunSummary returns aggregated run stats for a single pipeline --
// auth: PipelineTokenAuthByPipelineID, which already resolved and stashed
// the pipeline in context (accepts either the platform's X-Api-Key or that
// pipeline's own X-Pipeline-Token).
func (h *Handler) PipelineRunSummary(w http.ResponseWriter, r *http.Request) {
	p := pipelineFromContext(r.Context())
	summary, err := h.pipeline.GetPipelineRunSummary(r.Context(), p.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to get summary"})
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

// writeServiceError maps service-layer sentinel errors to HTTP statuses;
// their messages are written for the end user. Anything else is a 500
// with a generic message.
func writeServiceError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, services.ErrNotFound):
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrConflict):
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrForbidden):
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "you are not an approver for this environment"})
	case errors.Is(err, services.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrSecretsUnavailable), errors.Is(err, services.ErrExecutorUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "KubeOpera-run pipelines are not enabled on this installation"})
	default:
		slog.Error(fallback, "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: fallback})
	}
}

func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
