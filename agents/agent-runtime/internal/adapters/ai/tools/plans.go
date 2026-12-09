package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/gate"
)

// Planners returns a dry run for each change tool, shown to the person who
// approves it. Each one asks the service that would make the change what it
// would do, and changes nothing: nodes-manager for drains, kubeopera-api
// for deployment restarts, incident-manager for runbooks.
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
func (u *ServiceURLs) restartDeployment(p RollbackDeploymentParams, dryRun bool) (string, error) {
	if u.KubeOperaInternalKey == "" {
		return "", fmt.Errorf("KUBEOPERA_INTERNAL_API_KEY is not configured")
	}
	body, _ := json.Marshal(map[string]any{
		"namespace":       p.Namespace,
		"deployment_name": p.DeploymentName,
		"reason":          "Approved in agent-runtime (rollback_deployment)",
		"dry_run":         dryRun,
	})
	data, err := postJSONWithKey(u.KubeOperaAPI+"/internal/v1/deployments/restart", u.KubeOperaInternalKey, body)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
