package agents

import "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"

type AgentConfig struct {
	// Tier selects the model through the gateway; never hard-code a model ID here.
	Tier          Tier
	SystemPrompt  string
	MaxIterations int
	Tools         []string // nil = all tools (write tools are still filtered by the runner)
}

var Registry = map[domain.AgentType]AgentConfig{
	domain.AgentTypeSRE: {
		Tier:          TierStandard,
		SystemPrompt:  sreSystemPrompt,
		MaxIterations: 20,
		Tools:         nil,
	},
	domain.AgentTypeSecurity: {
		Tier:          TierFast,
		SystemPrompt:  securitySystemPrompt,
		MaxIterations: 10,
		Tools: []string{
			"get_security_posture", "get_cluster_list", "get_anomaly_events",
			"get_incidents", "get_agent_telemetry",
		},
	},
	domain.AgentTypeCost: {
		Tier:          TierFast,
		SystemPrompt:  costSystemPrompt,
		MaxIterations: 10,
		Tools: []string{
			"get_cluster_cost", "get_optimization_report", "get_scaling_forecasts",
			"get_cluster_list", "get_multi_cluster_overview",
		},
	},
	domain.AgentTypeIncident: {
		Tier:          TierStandard,
		SystemPrompt:  incidentSystemPrompt,
		MaxIterations: 15,
		Tools: []string{
			"get_incidents", "get_anomaly_events", "get_cluster_health", "get_pod_metrics",
			"get_node_metrics", "get_action_log", "get_recommendations", "get_agent_telemetry",
			"execute_runbook", "get_runbook_execution", "generate_post_incident_report",
			"drain_node_action", "rollback_deployment",
		},
	},
	domain.AgentTypeAppAdvisor: {
		Tier:          TierStandard,
		SystemPrompt:  appAdvisorSystemPrompt,
		MaxIterations: 12,
		Tools: []string{
			"get_app_profile", "get_app_advice", "get_app_live_metrics",
			"get_cluster_health", "get_pod_metrics", "get_anomaly_events",
			"get_recommendations",
		},
	},
	domain.AgentTypeLoadTestAnalyst: {
		Tier:          TierStandard,
		SystemPrompt:  loadTestSystemPrompt,
		MaxIterations: 10,
		Tools: []string{
			"get_load_test_analysis", "get_optimization_status",
			"get_cluster_health", "get_pod_metrics", "get_node_metrics",
			"get_scaling_forecasts", "get_anomaly_events",
		},
	},
	domain.AgentTypeNodeOps: {
		Tier:          TierStandard,
		SystemPrompt:  nodeOpsSystemPrompt,
		MaxIterations: 15,
		Tools: []string{
			"get_node_pools", "get_node_claims", "get_scheduling_decisions", "get_spot_market",
			"get_consolidation_plan", "get_workload_placement", "get_cluster_health",
			"get_incidents", "get_anomaly_events", "drain_node_action",
		},
	},
}
