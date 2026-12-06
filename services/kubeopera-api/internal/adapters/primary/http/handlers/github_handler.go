package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// GitHubHandler connects a tenant's GitHub accounts through the Tantilium
// GitHub App and lists what they shared with it, for the new-app wizard.
// With the app unconfigured (svc nil) the status route says so and every
// other route answers 503, so the UI can keep the option as coming soon.
type GitHubHandler struct {
	svc    *services.GitHubService
	logger *zap.Logger
}

func NewGitHubHandler(svc *services.GitHubService, logger *zap.Logger) *GitHubHandler {
	return &GitHubHandler{svc: svc, logger: logger}
}

func (h *GitHubHandler) respondError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	render.Status(r, code)
	render.JSON(w, r, map[string]string{"error": msg})
}

func (h *GitHubHandler) fail(w http.ResponseWriter, r *http.Request, err error, msg string) {
	var appErr *pkgerrors.AppError
	if errors.As(err, &appErr) {
		switch appErr.Code {
		case "NOT_FOUND":
			h.respondError(w, r, http.StatusNotFound, appErr.Message)
			return
		case "VALIDATION_ERROR":
			h.respondError(w, r, http.StatusBadRequest, appErr.Message)
			return
		}
	}
	h.logger.Error(msg, zap.Error(err))
	h.respondError(w, r, http.StatusBadGateway, msg)
}

// ready checks the app is configured and the caller belongs to a tenant
// (connections are per tenant; staff accounts have none).
func (h *GitHubHandler) ready(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.svc == nil {
		h.respondError(w, r, http.StatusServiceUnavailable, "GitHub connect is not configured")
		return "", false
	}
	tenantID := middleware.GetTenantID(r.Context())
	if tenantID == "" {
		h.respondError(w, r, http.StatusForbidden, "GitHub connections belong to a tenant account")
		return "", false
	}
	return tenantID, true
}

func parseInstallationID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// Status godoc
// @Summary GitHub connect status
// @Description Whether GitHub connect is available, and the tenant's connected GitHub accounts.
// @Tags Integrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /integrations/github [get]
func (h *GitHubHandler) Status(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	if h.svc == nil || tenantID == "" {
		render.JSON(w, r, map[string]interface{}{"enabled": false, "installations": []interface{}{}})
		return
	}
	insts, err := h.svc.Installations(r.Context(), tenantID)
	if err != nil {
		h.logger.Error("list GitHub installations failed", zap.Error(err))
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load GitHub connections")
		return
	}
	render.JSON(w, r, map[string]interface{}{"enabled": true, "installations": insts})
}

// InstallURL godoc
// @Summary Start connecting a GitHub account
// @Description The GitHub page to install the Tantilium app on; GitHub then redirects to the frontend callback with code, installation_id and state.
// @Tags Integrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} map[string]string
// @Router /integrations/github/install-url [get]
func (h *GitHubHandler) InstallURL(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	render.JSON(w, r, map[string]string{"url": h.svc.InstallURL(tenantID, middleware.GetUserID(r.Context()))})
}

// Callback godoc
// @Summary Finish connecting a GitHub account
// @Tags Integrations
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param body body object true "{code, installation_id, state} from GitHub's redirect"
// @Success 200 {object} models.GitHubInstallation
// @Router /integrations/github/callback [post]
func (h *GitHubHandler) Callback(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	var req struct {
		Code           string `json:"code"`
		InstallationID int64  `json:"installation_id"`
		State          string `json:"state"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	inst, err := h.svc.Connect(r.Context(), tenantID, middleware.GetUserID(r.Context()), middleware.GetUserEmail(r.Context()),
		req.Code, req.InstallationID, req.State)
	if err != nil {
		h.fail(w, r, err, "Could not confirm the installation with GitHub")
		return
	}
	render.JSON(w, r, inst)
}

// Disconnect godoc
// @Summary Disconnect a GitHub account
// @Description Unlinks it from this tenant. The app stays installed on GitHub until the account owner removes it there.
// @Tags Integrations
// @Security BearerAuth
// @Param installationId path int true "Installation ID"
// @Success 204
// @Router /integrations/github/installations/{installationId} [delete]
func (h *GitHubHandler) Disconnect(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	id, ok := parseInstallationID(chi.URLParam(r, "installationId"))
	if !ok {
		h.respondError(w, r, http.StatusBadRequest, "installation ID must be a positive whole number")
		return
	}
	if err := h.svc.Disconnect(r.Context(), tenantID, id); err != nil {
		h.fail(w, r, err, "Failed to disconnect GitHub account")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Repos godoc
// @Summary Repositories shared with Tantilium
// @Description Every repository the tenant's connected accounts shared with the app. unavailable lists installations GitHub no longer recognises.
// @Tags Integrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /integrations/github/repos [get]
func (h *GitHubHandler) Repos(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	repos, unavailable, err := h.svc.Repositories(r.Context(), tenantID)
	if err != nil {
		h.fail(w, r, err, "Failed to list repositories from GitHub")
		return
	}
	if unavailable == nil {
		unavailable = []int64{}
	}
	render.JSON(w, r, map[string]interface{}{"repos": repos, "unavailable_installations": unavailable})
}

// repoParams reads owner/repo from the path and installation_id from the
// query.
func (h *GitHubHandler) repoParams(w http.ResponseWriter, r *http.Request) (string, int64, bool) {
	id, ok := parseInstallationID(r.URL.Query().Get("installation_id"))
	if !ok {
		h.respondError(w, r, http.StatusBadRequest, "installation_id must be a positive whole number")
		return "", 0, false
	}
	return chi.URLParam(r, "owner") + "/" + chi.URLParam(r, "repo"), id, true
}

// Branches godoc
// @Summary A repository's branches
// @Tags Integrations
// @Security BearerAuth
// @Produce json
// @Param owner path string true "Owner"
// @Param repo path string true "Repository"
// @Param installation_id query int true "Installation the repository is shared with"
// @Success 200 {object} map[string]interface{}
// @Router /integrations/github/repos/{owner}/{repo}/branches [get]
func (h *GitHubHandler) Branches(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	fullName, id, ok := h.repoParams(w, r)
	if !ok {
		return
	}
	branches, err := h.svc.Branches(r.Context(), tenantID, id, fullName)
	if err != nil {
		h.fail(w, r, err, "Failed to list branches from GitHub")
		return
	}
	render.JSON(w, r, map[string]interface{}{"branches": branches})
}

// Detect godoc
// @Summary How a repository runs
// @Description Best guess at runtime, framework, start command and port, with the files it is based on, and whether there is a Dockerfile to build from.
// @Tags Integrations
// @Security BearerAuth
// @Produce json
// @Param owner path string true "Owner"
// @Param repo path string true "Repository"
// @Param installation_id query int true "Installation the repository is shared with"
// @Param branch query string true "Branch"
// @Success 200 {object} models.RepoDetection
// @Router /integrations/github/repos/{owner}/{repo}/detect [get]
func (h *GitHubHandler) Detect(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.ready(w, r)
	if !ok {
		return
	}
	fullName, id, ok := h.repoParams(w, r)
	if !ok {
		return
	}
	branch := r.URL.Query().Get("branch")
	if branch == "" {
		h.respondError(w, r, http.StatusBadRequest, "branch is required")
		return
	}
	d, err := h.svc.Detect(r.Context(), tenantID, id, fullName, branch)
	if err != nil {
		h.fail(w, r, err, "Failed to read the repository from GitHub")
		return
	}
	render.JSON(w, r, d)
}
