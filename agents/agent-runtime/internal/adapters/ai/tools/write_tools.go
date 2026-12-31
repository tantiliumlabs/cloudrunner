package tools

// WriteTools change the cluster: they drain nodes, roll back or restart
// deployments, or run runbook steps. They are marked EffectWrite, so the policy gate
// (internal/core/gate) decides every call: with the default policy each one
// becomes an approval a person reviews, and automatic runs can only ever
// propose. The action endpoints behind them execute immediately once called.
var WriteTools = map[string]bool{
	"drain_node_action":   true,
	"rollback_deployment": true,
	"restart_deployment":  true,
	"execute_runbook":     true,
}

// AgentOnlyTools are read tools that use the platform's own key, so they
// aren't served over MCP, where the caller could name any tenant. In an
// agent run the namespace of a tenant's run is fixed.
var AgentOnlyTools = map[string]bool{
	"get_deployment_revisions": true,
	"get_app_memory_trend":     true,
}

// IsWriteTool reports whether a tool changes cluster state.
func IsWriteTool(name string) bool { return WriteTools[name] }
