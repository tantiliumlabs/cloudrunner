package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// BuildHandler is the tenant-aware gateway in front of build-service's
// Kaniko build CRUD -- mirrors PipelineHandler exactly (build-service has
// no JWT-parsing capability and trusts whichever tenant_id the holder of
// its platform API key asserts; this handler is that trusted holder,
// resolving tenant_id from the caller's own JWT and always
// overwriting/injecting it server-side).
type BuildHandler struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	logger     *zap.Logger
	// crClient is nil-safe (see CreateBuild) -- registry-credential
	// provisioning is a Phase 9 addition, not something every deployment
	// necessarily has wired up yet.
	crClient *kubernetesadapter.CRClient
	// github is nil unless the GitHub App is configured; see
	// withGitHubToken.
	github *services.GitHubService
}

func NewBuildHandler(baseURL, apiKey string, crClient *kubernetesadapter.CRClient, logger *zap.Logger) *BuildHandler {
	return &BuildHandler{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		logger:     logger,
		crClient:   crClient,
	}
}

// WithGitHub lets builds name a connected GitHub installation instead of
// carrying a git token.
func (h *BuildHandler) WithGitHub(svc *services.GitHubService) *BuildHandler {
	h.github = svc
	return h
}

// withGitHubToken handles an optional github_installation_id in a build
// request: the field is removed, and for a build (mint true) a read-only
// token for just that repository is minted and sent to build-service as
// git_token. The token is never returned to the caller. Requests without
// the field pass through unchanged. On failure it returns the status and
// message to answer with.
func (h *BuildHandler) withGitHubToken(r *http.Request, tenantID string, body []byte, mint bool) ([]byte, int, string) {
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, http.StatusBadRequest, "invalid JSON"
	}
	raw, ok := m["github_installation_id"]
	if !ok {
		return body, 0, ""
	}
	delete(m, "github_installation_id")
	if mint {
		if h.github == nil {
			return nil, http.StatusServiceUnavailable, "GitHub connect is not configured"
		}
		id, _ := raw.(float64)
		repo, _ := m["repository"].(string)
		if id <= 0 || id != float64(int64(id)) || repo == "" {
			return nil, http.StatusBadRequest, "github_installation_id and repository are required together"
		}
		token, err := h.github.RepoToken(r.Context(), tenantID, int64(id), repo)
		if err != nil {
			var appErr *pkgerrors.AppError
			if errors.As(err, &appErr) && appErr.Code == "NOT_FOUND" {
				return nil, http.StatusNotFound, "That repository is not shared with Tantilium on GitHub"
			}
			h.logger.Error("minting GitHub repository token failed", zap.String("tenant_id", tenantID), zap.Error(err))
			return nil, http.StatusBadGateway, "Could not get access to the repository from GitHub"
		}
		m["git_token"] = token
	}
	out, err := json.Marshal(m)
	if err != nil {
		return nil, http.StatusBadRequest, "invalid JSON"
	}
	return out, 0, ""
}

func (h *BuildHandler) forward(w http.ResponseWriter, r *http.Request, method, path string, body []byte) {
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
		h.logger.Error("build-service request failed", zap.String("path", path), zap.Error(err))
		render.Status(r, http.StatusBadGateway)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Gateway", Message: "build-service is unreachable", Code: http.StatusBadGateway})
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// withTenantID mirrors pipeline_handler.go's helper of the same name --
// decodes body as a JSON object, force-sets tenant_id, re-encodes. The
// caller's own JSON never gets to assert a tenant_id itself.
func withBuildTenantID(body []byte, tenantID string) ([]byte, error) {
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

func (h *BuildHandler) CreateBuild(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid request body", Code: http.StatusBadRequest})
		return
	}
	body, err := withBuildTenantID(raw, tenantID)
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid JSON", Code: http.StatusBadRequest})
		return
	}
	body, code, msg := h.withGitHubToken(r, tenantID, body, true)
	if code != 0 {
		render.Status(r, code)
		render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: msg, Code: code})
		return
	}

	// Must exist before build-service's Kaniko Job tries to push --
	// idempotent (a no-op past this tenant's first-ever build), so paid
	// for once, not on every build. A failure here means the eventual
	// push will fail anyway (no credential to push with), so fail fast
	// with a clear reason instead of a confusing Kaniko-side error later.
	if h.crClient != nil {
		if err := h.crClient.EnsureTenantRegistryCredentials(r.Context(), tenantID); err != nil {
			h.logger.Error("failed to ensure registry credentials", zap.String("tenant_id", tenantID), zap.Error(err))
			render.Status(r, http.StatusInternalServerError)
			render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "failed to provision registry credentials", Code: http.StatusInternalServerError})
			return
		}
	}

	h.forward(w, r, http.MethodPost, "/api/v1/builds", body)
}

func (h *BuildHandler) ListBuilds(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	q := url.Values{"tenant_id": {tenantID}}
	if appID := r.URL.Query().Get("app_id"); appID != "" {
		q.Set("app_id", appID)
	}
	if limit := r.URL.Query().Get("limit"); limit != "" {
		q.Set("limit", limit)
	}
	h.forward(w, r, http.MethodGet, "/api/v1/builds?"+q.Encode(), nil)
}

func (h *BuildHandler) GetBuild(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	id := chi.URLParam(r, "id")
	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/builds/%s?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID)), nil)
}

func (h *BuildHandler) GetBuildLogs(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	id := chi.URLParam(r, "id")
	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/builds/%s/logs?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID)), nil)
}

// CreateBuildConfig registers a repository+branch for webhook-triggered
// auto-rebuild -- same tenant-injection shape as CreateBuild.
func (h *BuildHandler) CreateBuildConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid request body", Code: http.StatusBadRequest})
		return
	}
	body, err := withBuildTenantID(raw, tenantID)
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "invalid JSON", Code: http.StatusBadRequest})
		return
	}
	// A config only drops github_installation_id: a minted token lasts an
	// hour, so storing one for later rebuilds would fail. build-service
	// can't mint its own yet, so webhook rebuilds of a private repository
	// connected this way don't authenticate.
	body, code, msg := h.withGitHubToken(r, tenantID, body, false)
	if code != 0 {
		render.Status(r, code)
		render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: msg, Code: code})
		return
	}

	// A registered config's future webhook-triggered builds push the same
	// way a direct CreateBuild does -- see CreateBuild's identical call
	// for why this needs to happen before build-service ever gets
	// involved, not just at build time (there's no live request to react
	// to when a webhook fires later).
	if h.crClient != nil {
		if err := h.crClient.EnsureTenantRegistryCredentials(r.Context(), tenantID); err != nil {
			h.logger.Error("failed to ensure registry credentials", zap.String("tenant_id", tenantID), zap.Error(err))
			render.Status(r, http.StatusInternalServerError)
			render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "failed to provision registry credentials", Code: http.StatusInternalServerError})
			return
		}
	}

	h.forward(w, r, http.MethodPost, "/api/v1/build-configs", body)
}

func (h *BuildHandler) ListBuildConfigs(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	q := url.Values{"tenant_id": {tenantID}}
	h.forward(w, r, http.MethodGet, "/api/v1/build-configs?"+q.Encode(), nil)
}

func (h *BuildHandler) DeleteBuildConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	id := chi.URLParam(r, "id")
	h.forward(w, r, http.MethodDelete, fmt.Sprintf("/api/v1/build-configs/%s?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID)), nil)
}

// TriggerBuildConfig is a manual "Build Now" action -- launches a build
// from an already-registered config without waiting for a push. Registry
// credentials only need (re-)provisioning here for a real tenant caller;
// a platform-admin caller has no tenant_id of their own to provision
// against -- the config's owning tenant already had its credentials
// ensured at CreateBuildConfig/CreateBuild time.
func (h *BuildHandler) TriggerBuildConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.ActingTenantID(r)
	id := chi.URLParam(r, "id")

	if h.crClient != nil && tenantID != "" {
		if err := h.crClient.EnsureTenantRegistryCredentials(r.Context(), tenantID); err != nil {
			h.logger.Error("failed to ensure registry credentials", zap.String("tenant_id", tenantID), zap.Error(err))
			render.Status(r, http.StatusInternalServerError)
			render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "failed to provision registry credentials", Code: http.StatusInternalServerError})
			return
		}
	}

	h.forward(w, r, http.MethodPost, fmt.Sprintf("/api/v1/build-configs/%s/trigger?tenant_id=%s", url.PathEscape(id), url.QueryEscape(tenantID)), nil)
}
