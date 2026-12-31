// Package mcp serves agent-runtime's tool catalogue over the Model Context
// Protocol and loads tools from other MCP servers, so every tool reaches a
// model the same way whether the caller is an agent, the chat or an external
// assistant.
package mcp

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// Metadata keys every served tool carries in _meta, for clients (and the
// policy gate in AG-4) that need more than the standard hints.
const (
	MetaEffect = "tantilium/effect" // read_only | write | side_effect
	MetaScope  = "tantilium/scope"  // tenant | platform
	// MetaTenantFilter, set to "X-Tenant-ID", marks a tool whose server
	// filters every call by the tenant header agent-runtime sends, so it is
	// safe for tenant runs without namespace injection.
	MetaTenantFilter = "tantilium/tenant_filter"
)

// NewServer builds an MCP server over the read-only part of a catalogue.
// Write tools are not served: over MCP there is no run for the policy gate to
// bind an approval to, so changes go through agent runs and Approvals.
func NewServer(version string, catalogue []llm.Tool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "tantilium-platform-tools", Version: version}, nil)
	for _, t := range catalogue {
		if t.Effect() != llm.EffectReadOnly || tools.IsWriteTool(t.Spec().Name) || tools.AgentOnlyTools[t.Spec().Name] {
			continue
		}
		s.AddTool(mcpTool(t), handler(t))
	}
	return s
}

func mcpTool(t llm.Tool) *mcp.Tool {
	spec := t.Spec()
	scope := "platform"
	if tools.TenantSafe(spec.Name) {
		scope = "tenant"
	}
	notDestructive := false
	return &mcp.Tool{
		Name:        spec.Name,
		Description: spec.Description,
		InputSchema: spec.Schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &notDestructive, IdempotentHint: true},
		Meta:        mcp.Meta{MetaEffect: t.Effect().String(), MetaScope: scope},
	}
}

func handler(t llm.Tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Extra != nil && req.Extra.Header != nil {
			ctx = tools.WithCallerAuth(ctx, req.Extra.Header.Get("Authorization"))
		}
		var input json.RawMessage
		if req.Params != nil {
			input = req.Params.Arguments
		}
		out := t.Call(ctx, input)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Content}}, IsError: out.IsError}, nil
	}
}

// Handler serves s over streamable HTTP. It is stateless: each request stands
// alone, so any replica can answer it. Mount it behind authentication.
func Handler(s *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}
