package main

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// gatewayLabels tells llm-gateway who each call is for, from the
// attribution the runner puts on the context.
func gatewayLabels(ctx context.Context) llm.CallLabels {
	a := usage.From(ctx)
	if a == nil {
		return llm.CallLabels{}
	}
	return llm.CallLabels{Tenant: a.TenantID, Agent: a.AgentType, Run: a.RunID, Kind: string(a.Kind),
		RunMaxCostUSD: a.RunMaxCostUSD, RunMaxTokens: a.RunMaxTokens}
}

// userFacing turns the gateway's answers meant for the person (a spent cap
// or quota, no key) into a UserError, so runs and chat show them and do not
// retry.
type userFacing struct{ llm.Model }

func (m userFacing) Generate(ctx context.Context, req *llm.Request, onEvent func(llm.Event)) (*llm.Response, error) {
	resp, err := m.Model.Generate(ctx, req, onEvent)
	if msg, ok := llm.GatewayMessage(err); ok {
		return resp, &domain.UserError{Msg: msg}
	}
	return resp, err
}
