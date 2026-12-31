package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/telemetry"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// Chat types live in domain so the HTTP adapter needs no runner import.
type (
	ChatMessage = domain.ChatMessage
	ChatEvent   = domain.ChatEvent
	ChatCaller  = domain.ChatCaller
	ChatSource  = domain.ChatSource
)

// Chat limits: the client sends the whole history each turn.
const (
	maxChatMessages     = 40
	maxChatMessageBytes = 32 * 1024
	chatMaxOutputTokens = 8000
)

// ErrBadChat is a request the caller must fix.
var ErrBadChat = domain.ErrBadChat

func validateChat(msgs []ChatMessage) ([]llm.Message, error) {
	if len(msgs) == 0 {
		return nil, fmt.Errorf("%w: no messages", ErrBadChat)
	}
	if len(msgs) > maxChatMessages {
		msgs = msgs[len(msgs)-maxChatMessages:]
	}
	out := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		if len(m.Content) > maxChatMessageBytes {
			return nil, fmt.Errorf("%w: a message is longer than %d bytes", ErrBadChat, maxChatMessageBytes)
		}
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		role := llm.RoleUser
		switch m.Role {
		case "user":
		case "assistant":
			role = llm.RoleAssistant
		default:
			return nil, fmt.Errorf("%w: role %q", ErrBadChat, m.Role)
		}
		out = append(out, llm.Message{Role: role, Parts: []llm.Part{{Kind: llm.PartText, Text: m.Content}}})
	}
	// Trimming to the last N can leave an assistant turn first.
	for len(out) > 0 && out[0].Role != llm.RoleUser {
		out = out[1:]
	}
	if len(out) == 0 || out[len(out)-1].Role != llm.RoleUser {
		return nil, fmt.Errorf("%w: the last message must be from the user", ErrBadChat)
	}
	return out, nil
}

// chatTools is the catalogue a chat caller may use. Chat never gets write
// tools, and a customer gets only the app tools.
func (r *StreamingRunner) chatTools(caller ChatCaller) []llm.Tool {
	cfg := agents.Chat()
	if caller.Customer {
		return filterTools(withoutWriteTools(r.allTools), cfg.TenantTools)
	}
	return filterTools(withoutWriteTools(r.allTools), cfg.Tools, cfg.MCPServers...)
}

// chatTool reports tool use to the client around each call, and the
// passages a document search found, so the answer can show its sources.
type chatTool struct {
	llm.Tool
	emit func(ChatEvent)
}

func (t chatTool) Call(ctx context.Context, input json.RawMessage) llm.ToolOutput {
	name := t.Spec().Name
	t.emit(ChatEvent{Type: "tool_start", Tool: name})
	out := t.Tool.Call(ctx, input)
	t.emit(ChatEvent{Type: "tool_end", Tool: name, Failed: out.IsError})
	if !out.IsError && strings.HasSuffix(name, "__"+searchDocsTool) {
		if sources := parseSearchSources(out.Content); len(sources) > 0 {
			t.emit(ChatEvent{Type: "sources", Tool: name, Sources: sources})
		}
	}
	return out
}

// Chat answers the conversation, streaming events to emit. emit is called
// from several goroutines (tools run in parallel) and must be safe for that.
// It returns the tokens used, even on failure.
func (r *StreamingRunner) Chat(ctx context.Context, caller ChatCaller, history []ChatMessage, emit func(ChatEvent)) (used int64, err error) {
	msgs, err := validateChat(history)
	if err != nil {
		return 0, err
	}
	cfg := agents.Chat()
	ctx = usage.With(ctx, usage.Attribution{Kind: domain.UsageChat, TenantID: caller.TenantID, AgentType: cfg.ID})
	ctx, span := telemetry.StartAgent(ctx, telemetry.AgentSpan{Agent: cfg.ID, AgentVersion: cfg.Version, Tenant: caller.TenantID})
	var res *llm.LoopResult
	defer func() { telemetry.EndAgent(span, res, err) }()
	system := cfg.SystemPrompt + "\n\nToday's date: " + time.Now().UTC().Format("2006-01-02")
	if caller.Customer {
		system += agents.CustomerChatContext(caller.TenantID)
	}
	req := llm.Request{
		Tier:      cfg.Tier,
		System:    system,
		Messages:  msgs,
		MaxTokens: chatMaxOutputTokens,
		Cache:     true,
		Tenant:    caller.TenantID,
	}
	active := r.chatTools(caller)
	wrapped := make([]llm.Tool, len(active))
	for i, t := range active {
		wrapped[i] = chatTool{Tool: t, emit: emit}
	}
	ctx = tools.WithCallerAuth(ctx, caller.Authorization)

	res, err = llm.RunLoop(ctx, r.gateway, req, wrapped, llm.LoopConfig{MaxIterations: cfg.MaxIterations}, func(e llm.Event) {
		if e.Kind == llm.EventText {
			emit(ChatEvent{Type: "text", Text: e.Text})
		}
	})
	if res != nil {
		used = res.Usage.Total()
		model := ""
		if res.Final != nil {
			model = res.Final.Model
		}
		slog.Info("chat answered", "tenant", caller.TenantID, "customer", caller.Customer, "model", model, "tokens", used, "iterations", res.Iterations)
	}
	if err != nil {
		return used, err
	}
	if res.Stop == llm.StopRefusal {
		return used, llm.ErrRefused
	}
	return used, nil
}
