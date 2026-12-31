package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// PipelineHandler is the tenant-aware gateway in front of cicd-gateway's
// pipeline CRUD. cicd-gateway itself has no JWT-parsing capability and no
// tenant concept beyond trusting whichever tenant_id the holder of its
// platform API key asserts -- this handler is that trusted holder. It
// resolves tenant_id from the caller's own JWT (via middleware.GetTenantID,
// the same call every other tenant-scoped resource in this service uses)
// and always overwrites/injects it server-side, so a tenant can never see
// or write another tenant's pipelines by editing a request body. The
// browser talks to this handler only -- cicd-gateway's own /api/v1/*
// routes are never reachable directly from the frontend, and its
// report-token-authenticated routes (a tenant's own external CI reporting
// its run status) are a completely separate trust boundary this handler
// has nothing to do with.
type PipelineHandler struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	logger     *zap.Logger

	// engine=argo pipelines only (see pipeline_argo_handler.go): build-
	// service holds each pipeline's git credential and executes runs;
	// appService validates that every promotion environment's app belongs
	// to the caller's tenant; crClient provisions the tenant's registry
	// push credential before any run can need it. All nil-safe.
	buildServiceURL    string
	buildServiceAPIKey string
	appService         *services.AppService
	crClient           *kubernetesadapter.CRClient
}

func NewPipelineHandler(
	baseURL, apiKey string,
	buildServiceURL, buildServiceAPIKey string,
	appService *services.AppService,
	crClient *kubernetesadapter.CRClient,
	logger *zap.Logger,
) *PipelineHandler {
	return &PipelineHandler{
		baseURL:            strings.TrimRight(baseURL, "/"),
		apiKey:             apiKey,
		httpClient:         &http.Client{Timeout: 10 * time.Second},
		logger:             logger,
		buildServiceURL:    strings.TrimRight(buildServiceURL, "/"),
		buildServiceAPIKey: buildServiceAPIKey,
		appService:         appService,
		crClient:           crClient,
	}
}

// forward proxies to cicd-gateway with the platform API key and returns
// its response verbatim (status + JSON body) -- cicd-gateway's response
// shapes are already exactly what the frontend expects.
func (h *PipelineHandler) forward(w http.ResponseWriter, r *http.Request, method, path string, body []byte) {
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, h.baseURL+path, reqBody)
	if err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "failed to build upstream request", Code: http.StatusInternalServerError})
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Api-Key", h.apiKey)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		h.logger.Error("cicd-gateway request failed", zap.String("path", path), zap.Error(err))
		render.Status(r, http.StatusBadGateway)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Gateway", Message: "cicd-gateway is unreachable", Code: http.StatusBadGateway})
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// withTenantID decodes body as a JSON object, force-sets its tenant_id
// field to tenantID (overwriting anything the caller sent), and
// re-encodes. Used for POST/PATCH bodies -- the frontend's own JSON never
// gets to assert a tenant_id itself.
func withTenantID(body []byte, tenantID string) ([]byte, error) {
	var m map[string]interface{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
	} else {
		m = map[string]interface{}{}
	}
	m["tenant_id"] = tenantID
	return json.Marshal(m)
}

func (h *PipelineHandler) ListPipelines(w http.ResponseWriter, r *http.Request) {
	tenantID := pipelineTenantID(r)
	q := url.Values{"tenant_id": {tenantID}}
	// Paging goes through too: without it cicd-gateway returns its default
	// 20, and Platform CI/CD (38 pipelines) silently lost the rest.
	// include=latest_run adds each pipeline's newest run to the list.
	for _, k := range []string{"cluster_id", "limit", "page", "include"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	h.forward(w, r, http.MethodGet, "/api/v1/pipelines?"+q.Encode(), nil)
}

func (h *PipelineHandler) CreatePipeline(w http.ResponseWriter, r *http.Request) {
	if h.refusePlatformDefinitionChange(w, r) {
		return
	}
	tenantID := pipelineTenantID(r)
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid request body", Code: http.StatusBadRequest})
		return
	}
	if isArgoPipeline(raw) {
		h.createArgoPipeline(w, r, raw)
		return
	}
	body, err := withTenantID(raw, tenantID)
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid JSON", Code: http.StatusBadRequest})
		return
	}
	h.forward(w, r, http.MethodPost, "/api/v1/pipelines", body)
}

func (h *PipelineHandler) GetPipeline(w http.ResponseWriter, r *http.Request) {
	tenantID := pipelineTenantID(r)
	id := chi.URLParam(r, "id")
	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/pipelines/%s?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID)), nil)
}

func (h *PipelineHandler) UpdatePipeline(w http.ResponseWriter, r *http.Request) {
	if h.refusePlatformDefinitionChange(w, r) {
		return
	}
	tenantID := pipelineTenantID(r)
	id := chi.URLParam(r, "id")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid request body", Code: http.StatusBadRequest})
		return
	}
	if hasArgoFields(raw) {
		h.updateArgoPipeline(w, r, id, raw)
		return
	}
	body, err := withTenantID(raw, tenantID)
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid JSON", Code: http.StatusBadRequest})
		return
	}
	h.forward(w, r, http.MethodPatch, fmt.Sprintf("/api/v1/pipelines/%s", url.PathEscape(id)), body)
}

func (h *PipelineHandler) DeletePipeline(w http.ResponseWriter, r *http.Request) {
	if h.refusePlatformDefinitionChange(w, r) {
		return
	}
	tenantID := pipelineTenantID(r)
	id := chi.URLParam(r, "id")
	path := fmt.Sprintf("/api/v1/pipelines/%s?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID))

	// Ownership check first: the git-credential cleanup below has no
	// tenant check of its own, so it must only ever run for a pipeline
	// this tenant actually owns.
	status, _, err := h.call(r.Context(), http.MethodGet, h.baseURL, h.apiKey, path, nil)
	if err == nil && status == http.StatusOK && h.buildServiceURL != "" {
		// An engine=argo pipeline's repository token lives in build-service
		// (git-creds-pipeline-<id>); a no-op for every other pipeline.
		// Best-effort: a leftover Secret is harmless, a failed delete here
		// shouldn't block deleting the pipeline itself.
		if st, _, err := h.call(r.Context(), http.MethodDelete, h.buildServiceURL, h.buildServiceAPIKey,
			fmt.Sprintf("/api/v1/pipelines/%s/git-credentials", url.PathEscape(id)), nil); err != nil || st >= 300 {
			h.logger.Warn("deleting pipeline git credentials failed", zap.String("pipeline_id", id), zap.Int("status", st), zap.Error(err))
		}
	}
	h.forward(w, r, http.MethodDelete, path, nil)
}

// ListRuns first confirms tenantID actually owns pipeline {id} (cicd-gateway's
// own ListRunsByPipeline has no tenant check at all -- it only filters by
// pipeline_id) before forwarding, so a tenant can't read another tenant's
// run history by guessing/passing a foreign pipeline id.
func (h *PipelineHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	tenantID := pipelineTenantID(r)
	id := chi.URLParam(r, "id")

	checkReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		fmt.Sprintf("%s/api/v1/pipelines/%s?tenant_id=%s", h.baseURL, url.PathEscape(id), url.QueryEscape(tenantID)), nil)
	if err == nil {
		checkReq.Header.Set("X-Api-Key", h.apiKey)
		if resp, err := h.httpClient.Do(checkReq); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound {
				render.Status(r, http.StatusNotFound)
				render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "pipeline not found", Code: http.StatusNotFound})
				return
			}
		}
	}

	q := url.Values{}
	if limit := r.URL.Query().Get("limit"); limit != "" {
		q.Set("limit", limit)
	}
	path := fmt.Sprintf("/api/v1/pipelines/%s/runs", url.PathEscape(id))
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	h.forward(w, r, http.MethodGet, path, nil)
}

func (h *PipelineHandler) RunSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := pipelineTenantID(r)
	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/tenants/%s/runs/summary", url.PathEscape(tenantID)), nil)
}

// GetPipelineSummary returns aggregated run stats for a single pipeline --
// same ownership check as ListRuns first (cicd-gateway's new
// /pipelines/{id}/runs/summary route, guarded by PipelineTokenAuthByPipelineID,
// accepts this handler's X-Api-Key with no tenant check of its own), so a
// tenant can't read another tenant's pipeline summary by guessing an id.
func (h *PipelineHandler) GetPipelineSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := pipelineTenantID(r)
	id := chi.URLParam(r, "id")

	checkReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		fmt.Sprintf("%s/api/v1/pipelines/%s?tenant_id=%s", h.baseURL, url.PathEscape(id), url.QueryEscape(tenantID)), nil)
	if err == nil {
		checkReq.Header.Set("X-Api-Key", h.apiKey)
		if resp, err := h.httpClient.Do(checkReq); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound {
				render.Status(r, http.StatusNotFound)
				render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "pipeline not found", Code: http.StatusNotFound})
				return
			}
		}
	}

	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/pipelines/%s/runs/summary", url.PathEscape(id)), nil)
}
