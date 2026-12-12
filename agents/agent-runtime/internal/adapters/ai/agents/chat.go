package agents

import (
	"fmt"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
)

// The platform chat (the AI sidebar) runs on agent-runtime as a conversation
// rather than a stored run. It is the platform-assistant agent.

// ChatAgentID is the chat's agent.
const ChatAgentID = "platform-assistant"

// ChatConfig is the chat agent's configuration and the tools a tenant user's
// chat gets.
type ChatConfig struct {
	AgentConfig
	TenantTools []string
}

// Chat returns the platform assistant's configuration.
func Chat() ChatConfig {
	d, ok := agentdefs.Lookup(ChatAgentID)
	if !ok {
		panic("agents: " + ChatAgentID + " is not defined")
	}
	return ChatConfig{AgentConfig: configFrom(d), TenantTools: d.TenantTools}
}

const customerChatContext = `

You are working for a tenant user (tenant %s). You can see only this tenant's CloudSpace and apps. Use get_app_profile, get_app_advice and get_app_live_metrics to help with their applications. Do not discuss platform-wide metrics, node pools, security posture or other tenants.`

// CustomerChatContext is appended to the chat prompt for a tenant user.
func CustomerChatContext(tenantID string) string {
	return fmt.Sprintf(customerChatContext, tenantID)
}
