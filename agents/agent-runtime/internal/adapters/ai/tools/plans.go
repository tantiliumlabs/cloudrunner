package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/gate"
)

// Planners returns a dry run for each change tool, shown to the person who
// approves it. Each one asks the service that would make the change what it
// would do, and changes nothing: nodes-manager for drains, kubeopera-api
// for restarts and rollbacks, incident-manager for runbooks.
func Planners(urls *ServiceURLs) map[string]gate.PlanFunc {
	return map[string]gate.PlanFunc{
		"drain_node_action": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p DrainNodeParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			token, err := urls.ServiceToken()
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.drainURL(p.NodeName, "/preview"), token)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Drains node %s. nodes-manager's preview of what it would evict and anything that blocks it:\n%s", p.NodeName, data), nil
		},
		"rollback_deployment": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p RollbackDeploymentParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			return urls.rollbackDeployment(p, true)
		},
		"restart_deployment": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p RestartDeploymentParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			return urls.restartDeployment(p, true)
		},
		"execute_runbook": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p ExecuteRunbookParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			token, err := urls.ServiceToken()
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.IncidentManager+"/api/v1/runbooks/"+url.PathEscape(p.RunbookID), token)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Runs these runbook steps against incident %s:\n%s", p.IncidentID, data), nil
		},
	}
}

// drainURL is nodes-manager's drain route for a node of the host cluster
// (suffix "" starts the drain, "/preview" only reports on it).
func (u *ServiceURLs) drainURL(node, suffix string) string {
	return u.NodesManager + "/api/v1/clusters/host/nodes/" + url.PathEscape(node) + "/drain" + suffix
}

// restartDeployment asks kubeopera-api for a rollout restart of one
// Deployment, or with dryRun for what the restart would do.
func (u *ServiceURLs) restartDeployment(p RestartDeploymentParams, dryRun bool) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"namespace":       p.Namespace,
		"deployment_name": p.DeploymentName,
		"reason":          "Approved in agent-runtime (restart_deployment)",
		"dry_run":         dryRun,
	})
	return u.kubeOperaInternal(http.MethodPost, "/deployments/restart", body)
}

// rollbackDeployment asks kubeopera-api to put an app back to an earlier
// revision, or with dryRun for what that would change.
func (u *ServiceURLs) rollbackDeployment(p RollbackDeploymentParams, dryRun bool) (string, error) {
	if p.Revision <= 0 {
		return "", fmt.Errorf("revision is required: list the versions with get_deployment_revisions")
	}
	body, _ := json.Marshal(map[string]any{
		"namespace":       p.Namespace,
		"deployment_name": p.DeploymentName,
		"revision":        p.Revision,
		"reason":          "Approved in agent-runtime (rollback_deployment)",
		"dry_run":         dryRun,
	})
	return u.kubeOperaInternal(http.MethodPost, "/deployments/rollback", body)
}

// kubeOperaInternal calls one of kubeopera-api's /internal/v1 routes. Its
// refusals say why, so the error carries the reason to the agent and to the
// person approving.
func (u *ServiceURLs) kubeOperaInternal(method, path string, body []byte) (string, error) {
	if u.KubeOperaInternalKey == "" {
		return "", fmt.Errorf("KUBEOPERA_INTERNAL_API_KEY is not configured")
	}
	req, err := http.NewRequest(method, u.KubeOperaAPI+"/internal/v1"+path, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", u.KubeOperaInternalKey)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("kubeopera-api: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return "", fmt.Errorf("kubeopera-api answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	data, err := io.ReadAll(resp.Body)
	return string(data), err
}
