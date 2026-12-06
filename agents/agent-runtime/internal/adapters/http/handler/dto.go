package handler

import "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"

type CreateRunRequest struct {
	AgentType domain.AgentType `json:"agent_type"`
	// ClusterID is only honored for a super_admin caller (unrestricted,
	// free-text). A customer caller must send TargetNamespace instead --
	// ClusterID is ignored for them, see createRun.
	ClusterID       string `json:"cluster_id"`
	TargetNamespace string `json:"target_namespace"`
	Prompt          string `json:"prompt"`
}

type CreateRunResponse struct {
	RunID     string `json:"run_id"`
	Status    string `json:"status"`
	StreamURL string `json:"stream_url"`
}
