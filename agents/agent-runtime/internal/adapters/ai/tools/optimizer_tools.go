package tools

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// Tools that used to exist only in the frontend chat (AG-3 moved the chat onto
// agent-runtime, so the catalogue here is now the only one).

func NewResourceOptimizerStatusTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_resource_optimizer_status",
		"Get the status of the ML-driven k8s-optimizer: platform status, last optimization cycle, cycles run, success rate, whether its model is trained and how many training samples it has",
		func(ctx context.Context, _ emptyParams) (string, error) {
			data, err := fetchJSON(urls.K8sOptimizer + "/api/v1/status")
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type ResourceOptimizerRecommendationsParams struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"description=Filter by namespace"`
}

func NewResourceOptimizerRecommendationsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[ResourceOptimizerRecommendationsParams](
		"get_resource_optimizer_recommendations",
		"Get the k8s-optimizer's latest recommendations: per deployment the action (scale_up, scale_down, update_resources), current and recommended replicas, CPU and memory request changes, confidence and reasoning",
		func(ctx context.Context, p ResourceOptimizerRecommendationsParams) (string, error) {
			data, err := fetchJSON(urls.K8sOptimizer + "/api/v1/recommendations" + buildQuery(map[string]string{"namespace": p.Namespace}))
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type PendingApprovalsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
}

func NewPendingApprovalsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[PendingApprovalsParams](
		"get_pending_approvals",
		"List remediation actions waiting for a person to approve them: action type, target, namespace, reason, confidence and when it was proposed. You cannot approve or reject actions; tell the user to do that on the Actions page (/monitoring/actions)",
		func(ctx context.Context, p PendingApprovalsParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.ActionAgent+"/api/v1/actions/pending"+buildQuery(map[string]string{"cluster_id": p.ClusterID}), token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}
