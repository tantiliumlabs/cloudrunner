package tools

// Tenant-triggered runs (run.TargetNamespace != "") get a restricted tool
// set and deterministic parameter injection instead of letting the LLM
// pick a cluster_id/namespace from prompt content -- see
// runner.injectTenantTarget and streaming_runner.go's tenant-safe
// filtering. Tools split into three groups:
//
//   - NamespaceParamTools: take a "namespace" JSON field -- injected with
//     the run's TargetNamespace.
//   - ClusterIDParamTools: take a "cluster_id" JSON field -- injected with
//     the run's TargetNamespace (tenant data is keyed by the vCluster's
//     host namespace, so this is the same identity, see the AI Operations
//     tenant-scoping plan).
//   - Everything else is excluded entirely from a tenant-triggered run:
//     genuinely host-cluster-wide (get_cluster_health, get_cluster_cost,
//     get_node_metrics, get_cluster_list, get_multi_cluster_overview,
//     get_node_pools, get_workload_placement, get_consolidation_plan,
//     get_optimization_status), scoped by an opaque ID with no verified
//     tenant-ownership check anywhere downstream (execute_runbook,
//     get_runbook_execution, generate_post_incident_report, get_node_claims
//     by pool_name, get_spot_market by region, get_load_test_analysis, the
//     app-advisor tools by app_id), or a destructive host-wide action
//     (drain_node_action can target any node on the shared host cluster,
//     and restart_deployment only reaches deployments on it).
//     get_pod_metrics is left out too: k8s-monitor doesn't serve the route
//     it calls, so it can only fail.
var NamespaceParamTools = map[string]bool{
	"get_optimization_report":  true,
	"get_app_memory_trend":     true,
	"get_incidents":            true, // app incidents carry the namespace, not a cluster_id
	"get_deployment_revisions": true,
	"rollback_deployment":      true,
}

var ClusterIDParamTools = map[string]bool{
	"get_security_posture":     true,
	"get_pipeline_status":      true,
	"get_anomaly_events":       true,
	"get_scaling_forecasts":    true,
	"get_scheduling_decisions": true,
	"get_alert_rules":          true,
}

// TenantSafe reports whether a tool can be deterministically scoped to one
// tenant's namespace/cluster_id, and is therefore safe to offer at all on
// a tenant-triggered run.
func TenantSafe(toolName string) bool {
	return NamespaceParamTools[toolName] || ClusterIDParamTools[toolName]
}
