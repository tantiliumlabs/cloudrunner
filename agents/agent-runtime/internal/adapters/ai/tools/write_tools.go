package tools

// WriteTools change the cluster: they drain nodes, roll back deployments or
// run runbook steps. They are marked EffectWrite, so the policy gate
// (internal/core/gate) decides every call: with the default policy each one
// becomes an approval a person reviews, and automatic runs can only ever
// propose. The action endpoints behind them execute immediately once called.
var WriteTools = map[string]bool{
	"drain_node_action":   true,
	"rollback_deployment": true,
	"execute_runbook":     true,
}

// IsWriteTool reports whether a tool changes cluster state.
func IsWriteTool(name string) bool { return WriteTools[name] }
