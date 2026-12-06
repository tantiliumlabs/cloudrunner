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
// would do, and changes nothing.
func Planners(urls *ServiceURLs) map[string]gate.PlanFunc {
	return map[string]gate.PlanFunc{
		"drain_node_action": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p DrainNodeParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			body, _ := json.Marshal(map[string]string{"node_name": p.NodeName})
			return urls.dryRun(ctx, urls.ActionAgent+"/api/v1/actions/drain?dry_run=true", body)
		},
		"rollback_deployment": func(ctx context.Context, input json.RawMessage) (string, error) {
			var p RollbackDeploymentParams
			if err := json.Unmarshal(input, &p); err != nil {
				return "", err
			}
			body, _ := json.Marshal(map[string]string{"namespace": p.Namespace, "deployment_name": p.DeploymentName})
			return urls.dryRun(ctx, urls.ActionAgent+"/api/v1/actions/rollback?dry_run=true", body)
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

func (u *ServiceURLs) dryRun(_ context.Context, target string, body []byte) (string, error) {
	token, err := u.ServiceToken()
	if err != nil {
		return "", err
	}
	data, err := postJSONWithBearer(target, token, body)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
