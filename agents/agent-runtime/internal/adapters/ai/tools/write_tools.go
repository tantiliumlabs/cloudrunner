package tools

// WriteTools change the cluster: they drain nodes, roll back deployments or
// run runbook steps. Until the policy and approval gate (AG-4) exists, the
// runner withholds them from every run unless AGENT_WRITE_TOOLS=on, and from
// automatically triggered runs always. The action endpoints behind them
// execute immediately, with no approval of their own.
var WriteTools = map[string]bool{
	"drain_node_action":   true,
	"rollback_deployment": true,
	"execute_runbook":     true,
}

// IsWriteTool reports whether a tool changes cluster state.
func IsWriteTool(name string) bool { return WriteTools[name] }
