package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

// engine=argo pipelines: KubeOpera itself runs the pipeline on Argo
// Workflows (build -> scan -> deploy, promoting through an ordered list of
// environments, each an existing app in one of the tenant's vClusters).
// This file adds what that needs on top of PipelineHandler's plain
// cicd-gateway proxying:
//
//   - environment validation: every environment's app must belong to the
//     caller's tenant (and its vCluster to the environment's CloudSpace) --
//     cicd-gateway trusts whatever this handler sends, and a run deploys
//     into exactly these apps;
//   - the git token is split off and handed to build-service (which holds
//     it as a Secret next to the pipeline pods) -- it never reaches
//     cicd-gateway or its database;
//   - run control (manual trigger, approve/reject a gated environment,
//     cancel) and stage logs, with the actor taken from the JWT.

const maxPipelineEnvironments = 10

var environmentNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

type pipelineEnvironmentInput struct {
	Name                 string   `json:"name"`
	CloudSpaceID         string   `json:"cloud_space_id"`
	TenantCRName         string   `json:"tenant_cr_name"`
	AppID                string   `json:"app_id"`
	RequiresApproval     bool     `json:"requires_approval"`
	ApproverUserIDs      []string `json:"approver_user_ids,omitempty"`
	ApprovalTimeoutHours int      `json:"approval_timeout_hours,omitempty"`
}

func decodeObject(raw []byte) (map[string]interface{}, error) {
	m := map[string]interface{}{}
	if len(raw) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func isArgoPipeline(raw []byte) bool {
	m, err := decodeObject(raw)
	if err != nil {
		return false
	}
	engine, _ := m["engine"].(string)
	return engine == "argo"
}

func hasArgoFields(raw []byte) bool {
	m, err := decodeObject(raw)
	if err != nil {
		return false
	}
	_, envs := m["environments"]
	_, token := m["git_token"]
	return envs || token || m["engine"] == "argo"
}

// validateEnvironments checks the ordered environment list against the
// caller's own apps and returns it normalized (cloud_space_id /
// tenant_cr_name filled from the app itself, app_name/namespace added for
// display). The returned error message is safe to show the user.
func (h *PipelineHandler) validateEnvironments(ctx context.Context, tenantID string, rawEnvs interface{}) ([]map[string]interface{}, string) {
	if h.appService == nil {
		return nil, "environment validation is unavailable"
	}
	buf, _ := json.Marshal(rawEnvs)
	var envs []pipelineEnvironmentInput
	if err := json.Unmarshal(buf, &envs); err != nil {
		return nil, "environments must be a list of {name, app_id, cloud_space_id, tenant_cr_name, requires_approval}"
	}
	if len(envs) > maxPipelineEnvironments {
		return nil, fmt.Sprintf("at most %d environments are supported", maxPipelineEnvironments)
	}

	names := map[string]bool{}
	apps := map[string]bool{}
	out := make([]map[string]interface{}, 0, len(envs))
	for i, env := range envs {
		if !environmentNameRe.MatchString(env.Name) {
			return nil, fmt.Sprintf("environment %d: name must be 1-32 lowercase letters, digits or '-'", i+1)
		}
		if names[env.Name] {
			return nil, fmt.Sprintf("environment %q is listed twice", env.Name)
		}
		names[env.Name] = true
		if env.AppID == "" {
			return nil, fmt.Sprintf("environment %q: an app is required", env.Name)
		}
		if apps[env.AppID] {
			return nil, fmt.Sprintf("environment %q: the same app can't be used by two environments", env.Name)
		}
		apps[env.AppID] = true

		app, err := h.appService.GetApp(ctx, env.AppID, tenantID)
		if err != nil {
			return nil, fmt.Sprintf("environment %q: app not found", env.Name)
		}
		if env.CloudSpaceID != "" && app.CloudSpaceID != env.CloudSpaceID {
			return nil, fmt.Sprintf("environment %q: app %s is not in the selected Cloud Space", env.Name, app.Name)
		}
		if env.TenantCRName != "" && app.TenantCRName != "" && app.TenantCRName != env.TenantCRName {
			return nil, fmt.Sprintf("environment %q: app %s is not in the selected vCluster", env.Name, app.Name)
		}
		tenantCRName := app.TenantCRName
		if tenantCRName == "" {
			tenantCRName = env.TenantCRName
		}
		timeout := env.ApprovalTimeoutHours
		if timeout <= 0 {
			timeout = 72
		}

		out = append(out, map[string]interface{}{
			"position":               i,
			"name":                   env.Name,
			"cloud_space_id":         app.CloudSpaceID,
			"tenant_cr_name":         tenantCRName,
			"app_id":                 app.ID,
			"app_name":               app.Name,
			"namespace":              app.Namespace,
			"requires_approval":      env.RequiresApproval,
			"approver_user_ids":      env.ApproverUserIDs,
			"approval_timeout_hours": timeout,
		})
	}
	return out, ""
}

// call makes one upstream request and returns its status and body,
// for flows that need to act on the response rather than stream it.
func (h *PipelineHandler) call(ctx context.Context, method, base, apiKey, path string, body interface{}) (int, []byte, error) {
	var reqBody io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reqBody = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reqBody)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Api-Key", apiKey)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, respBody, err
}

func (h *PipelineHandler) sendError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	render.Status(r, code)
	render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: msg, Code: code})
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// storeGitCredentials hands a pipeline's git token to build-service, which
// keeps it as the Secret git-creds-pipeline-<id> its clone step mounts.
func (h *PipelineHandler) storeGitCredentials(ctx context.Context, tenantID, pipelineID, gitToken string) error {
	if h.buildServiceURL == "" {
		return fmt.Errorf("build-service is not configured")
	}
	status, body, err := h.call(ctx, http.MethodPut, h.buildServiceURL, h.buildServiceAPIKey,
		fmt.Sprintf("/api/v1/pipelines/%s/git-credentials", url.PathEscape(pipelineID)),
		map[string]string{"tenant_id": tenantID, "git_token": gitToken})
	if err != nil {
		return err
	}
	if status >= 300 {
		return fmt.Errorf("build-service returned %d: %s", status, string(body))
	}
	return nil
}

// prepareArgoBody validates and normalizes an engine=argo create/update
// body in place, returning the extracted git token (if any).
func (h *PipelineHandler) prepareArgoBody(w http.ResponseWriter, r *http.Request, m map[string]interface{}) (gitToken string, ok bool) {
	tenantID := middleware.GetTenantID(r.Context())
	m["tenant_id"] = tenantID

	gitToken, _ = m["git_token"].(string)
	delete(m, "git_token")

	if rawEnvs, present := m["environments"]; present && rawEnvs != nil {
		envs, msg := h.validateEnvironments(r.Context(), tenantID, rawEnvs)
		if msg != "" {
			h.sendError(w, r, http.StatusUnprocessableEntity, msg)
			return "", false
		}
		m["environments"] = envs
	}

	// Runs push to this tenant's own registry path -- the credential must
	// exist before the first webhook fires (no live request to react to
	// then), same reasoning as BuildHandler.CreateBuildConfig.
	if h.crClient != nil {
		if err := h.crClient.EnsureTenantRegistryCredentials(r.Context(), tenantID); err != nil {
			h.logger.Error("failed to ensure registry credentials", zap.String("tenant_id", tenantID), zap.Error(err))
			h.sendError(w, r, http.StatusInternalServerError, "failed to provision registry credentials")
			return "", false
		}
	}
	return gitToken, true
}

func (h *PipelineHandler) createArgoPipeline(w http.ResponseWriter, r *http.Request, raw []byte) {
	m, err := decodeObject(raw)
	if err != nil {
		h.sendError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	gitToken, ok := h.prepareArgoBody(w, r, m)
	if !ok {
		return
	}
	tenantID := middleware.GetTenantID(r.Context())

	status, body, err := h.call(r.Context(), http.MethodPost, h.baseURL, h.apiKey, "/api/v1/pipelines", m)
	if err != nil {
		h.logger.Error("cicd-gateway request failed", zap.Error(err))
		h.sendError(w, r, http.StatusBadGateway, "cicd-gateway is unreachable")
		return
	}
	if status >= 300 || gitToken == "" {
		writeRaw(w, status, body)
		return
	}

	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	if err := h.storeGitCredentials(r.Context(), tenantID, created.ID, gitToken); err != nil {
		// Don't leave a pipeline behind that will fail every clone.
		h.logger.Error("storing pipeline git credentials failed, rolling back pipeline",
			zap.String("pipeline_id", created.ID), zap.Error(err))
		_, _, _ = h.call(r.Context(), http.MethodDelete, h.baseURL, h.apiKey,
			fmt.Sprintf("/api/v1/pipelines/%s?tenant_id=%s", url.PathEscape(created.ID), url.QueryEscape(tenantID)), nil)
		h.sendError(w, r, http.StatusBadGateway, "failed to store the repository access token")
		return
	}
	writeRaw(w, status, body)
}

func (h *PipelineHandler) updateArgoPipeline(w http.ResponseWriter, r *http.Request, id string, raw []byte) {
	m, err := decodeObject(raw)
	if err != nil {
		h.sendError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	gitToken, ok := h.prepareArgoBody(w, r, m)
	if !ok {
		return
	}
	tenantID := middleware.GetTenantID(r.Context())

	status, body, err := h.call(r.Context(), http.MethodPatch, h.baseURL, h.apiKey,
		fmt.Sprintf("/api/v1/pipelines/%s", url.PathEscape(id)), m)
	if err != nil {
		h.logger.Error("cicd-gateway request failed", zap.Error(err))
		h.sendError(w, r, http.StatusBadGateway, "cicd-gateway is unreachable")
		return
	}
	if status < 300 && gitToken != "" {
		if err := h.storeGitCredentials(r.Context(), tenantID, id, gitToken); err != nil {
			h.logger.Error("rotating pipeline git credentials failed", zap.String("pipeline_id", id), zap.Error(err))
			h.sendError(w, r, http.StatusBadGateway, "pipeline updated, but storing the new repository access token failed")
			return
		}
	}
	writeRaw(w, status, body)
}

// actorBody is the identity fields every run-control call records.
func actorBody(r *http.Request) map[string]interface{} {
	return map[string]interface{}{
		"tenant_id":     middleware.GetTenantID(r.Context()),
		"actor_user_id": middleware.GetUserID(r.Context()),
		"actor_email":   middleware.GetUserEmail(r.Context()),
	}
}

// TriggerRun: POST /pipelines/{id}/trigger {branch?, commit?} -- a manual
// "Run now" of an engine=argo pipeline.
func (h *PipelineHandler) TriggerRun(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	in, err := decodeObject(raw)
	if err != nil {
		h.sendError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	body := actorBody(r)
	for _, k := range []string{"branch", "commit"} {
		if v, ok := in[k].(string); ok && v != "" {
			body[k] = v
		}
	}
	buf, _ := json.Marshal(body)
	h.forward(w, r, http.MethodPost, fmt.Sprintf("/api/v1/pipelines/%s/trigger", url.PathEscape(id)), buf)
}

// GetRun: GET /pipelines/runs/{runId} -- one run with its stages and
// approval history.
func (h *PipelineHandler) GetRun(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	runID := chi.URLParam(r, "runId")
	h.forward(w, r, http.MethodGet, fmt.Sprintf("/api/v1/runs/%s?tenant_id=%s", url.PathEscape(runID), url.QueryEscape(tenantID)), nil)
}

func (h *PipelineHandler) decideEnvironment(w http.ResponseWriter, r *http.Request, decision string) {
	runID := chi.URLParam(r, "runId")
	env := chi.URLParam(r, "env")
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	in, err := decodeObject(raw)
	if err != nil {
		h.sendError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	body := actorBody(r)
	if c, ok := in["comment"].(string); ok {
		body["comment"] = c
	}
	buf, _ := json.Marshal(body)
	h.forward(w, r, http.MethodPost,
		fmt.Sprintf("/api/v1/runs/%s/environments/%s/%s", url.PathEscape(runID), url.PathEscape(env), decision), buf)
}

// ApproveEnvironment: POST /pipelines/runs/{runId}/environments/{env}/approve {comment?}
func (h *PipelineHandler) ApproveEnvironment(w http.ResponseWriter, r *http.Request) {
	h.decideEnvironment(w, r, "approve")
}

// RejectEnvironment: POST /pipelines/runs/{runId}/environments/{env}/reject {comment?}
func (h *PipelineHandler) RejectEnvironment(w http.ResponseWriter, r *http.Request) {
	h.decideEnvironment(w, r, "reject")
}

// CancelRun: POST /pipelines/runs/{runId}/cancel
func (h *PipelineHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "runId")
	buf, _ := json.Marshal(actorBody(r))
	h.forward(w, r, http.MethodPost, fmt.Sprintf("/api/v1/runs/%s/cancel", url.PathEscape(runID)), buf)
}

// GetStageLogs: GET /pipelines/runs/{runId}/stages/{stage}/logs -- full
// logs of one stage's pod, served by build-service (which executes runs
// and checks the run belongs to tenant_id itself).
func (h *PipelineHandler) GetStageLogs(w http.ResponseWriter, r *http.Request) {
	tenantID := middleware.GetTenantID(r.Context())
	runID := chi.URLParam(r, "runId")
	stage := chi.URLParam(r, "stage")
	if h.buildServiceURL == "" {
		h.sendError(w, r, http.StatusServiceUnavailable, "build-service is not configured")
		return
	}
	status, body, err := h.call(r.Context(), http.MethodGet, h.buildServiceURL, h.buildServiceAPIKey,
		fmt.Sprintf("/api/v1/pipeline-runs/%s/stages/%s/logs?tenant_id=%s", url.PathEscape(runID), url.PathEscape(stage), url.QueryEscape(tenantID)), nil)
	if err != nil {
		h.logger.Error("build-service request failed", zap.Error(err))
		h.sendError(w, r, http.StatusBadGateway, "build-service is unreachable")
		return
	}
	writeRaw(w, status, body)
}
