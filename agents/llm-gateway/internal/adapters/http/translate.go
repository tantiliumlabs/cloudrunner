package http

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// Translation carries text, tool calls and tool results between the two API
// formats through pkg/llm. It is used only when an alias falls to a model
// whose provider speaks the other format; anything it cannot carry (images,
// server tools) skips that model instead of being dropped silently.

func invalid(msg string) error {
	return &domain.UserError{Status: http.StatusBadRequest, Type: "invalid_request_error", Msg: msg}
}

// --- Anthropic Messages request -> llm.Request ---

type aBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	ToolUseID    string          `json:"tool_use_id"`
	Content      json.RawMessage `json:"content"`
	IsError      bool            `json:"is_error"`
	CacheControl json.RawMessage `json:"cache_control"`
}

type aRequest struct {
	MaxTokens int64           `json:"max_tokens"`
	System    json.RawMessage `json:"system"`
	Messages  []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	} `json:"tools"`
	Thinking *struct {
		Type string `json:"type"`
	} `json:"thinking"`
	OutputConfig struct {
		Effort string `json:"effort"`
	} `json:"output_config"`
	CacheControl json.RawMessage `json:"cache_control"`
}

// blocks reads Anthropic content: a string or an array of blocks.
func blocks(raw json.RawMessage) ([]aBlock, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []aBlock{{Type: "text", Text: s}}, nil
	}
	var out []aBlock
	err := json.Unmarshal(raw, &out)
	return out, err
}

func anthropicToLLM(body []byte) (*llm.Request, error) {
	var in aRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, invalid("request body is not a Messages request: " + err.Error())
	}
	req := &llm.Request{MaxTokens: in.MaxTokens, Cache: len(in.CacheControl) > 0}
	sys, err := blocks(in.System)
	if err != nil {
		return nil, invalid("system: " + err.Error())
	}
	var sb []string
	for _, b := range sys {
		if b.Type == "text" {
			sb = append(sb, b.Text)
		}
		req.Cache = req.Cache || len(b.CacheControl) > 0
	}
	req.System = strings.Join(sb, "\n\n")
	for i, m := range in.Messages {
		bs, err := blocks(m.Content)
		if err != nil {
			return nil, invalid("messages[" + itoa(i) + "].content: " + err.Error())
		}
		msg := llm.Message{Role: llm.RoleUser}
		if m.Role == "assistant" {
			msg.Role = llm.RoleAssistant
		}
		for _, b := range bs {
			switch b.Type {
			case "text":
				msg.Parts = append(msg.Parts, llm.Part{Kind: llm.PartText, Text: b.Text})
			case "tool_use":
				input := b.Input
				if len(input) == 0 {
					input = json.RawMessage(`{}`)
				}
				msg.Parts = append(msg.Parts, llm.Part{Kind: llm.PartToolCall, ToolCall: &llm.ToolCall{ID: b.ID, Name: b.Name, Input: input}})
			case "tool_result":
				inner, err := blocks(b.Content)
				if err != nil {
					return nil, invalid("tool_result content: " + err.Error())
				}
				var parts []string
				for _, ib := range inner {
					if ib.Type != "text" {
						return nil, errUnsupported{what: ib.Type + " in a tool result"}
					}
					parts = append(parts, ib.Text)
				}
				msg.Parts = append(msg.Parts, llm.Part{Kind: llm.PartToolResult, ToolResult: &llm.ToolResult{CallID: b.ToolUseID, Content: strings.Join(parts, "\n"), IsError: b.IsError}})
			case "thinking", "redacted_thinking":
				// Signed reasoning only replays to the model that wrote it.
			default:
				return nil, errUnsupported{what: b.Type + " content"}
			}
			req.Cache = req.Cache || len(b.CacheControl) > 0
		}
		req.Messages = append(req.Messages, msg)
	}
	for _, t := range in.Tools {
		if t.Type != "" && t.Type != "custom" {
			return nil, errUnsupported{what: "server tool " + t.Type}
		}
		req.Tools = append(req.Tools, llm.ToolSpec{Name: t.Name, Description: t.Description, Schema: schemaOrEmpty(t.InputSchema)})
	}
	if in.Thinking != nil && (in.Thinking.Type == "enabled" || in.Thinking.Type == "adaptive") {
		req.Thinking = true
	}
	req.Effort = llm.Effort(in.OutputConfig.Effort)
	return req, nil
}

func schemaOrEmpty(s json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(s)) == 0 || string(s) == "null" {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return s
}

// --- OpenAI Chat Completions request -> llm.Request ---

type oToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oRequest struct {
	Messages []struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []oToolCall     `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
	} `json:"messages"`
	Tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	} `json:"tools"`
	MaxTokens           int64  `json:"max_tokens"`
	MaxCompletionTokens int64  `json:"max_completion_tokens"`
	ReasoningEffort     string `json:"reasoning_effort"`
}

// oText reads OpenAI content: a string, null, or an array of parts.
func oText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	if raw[0] == '"' {
		var s string
		err := json.Unmarshal(raw, &s)
		return s, err
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type != "text" {
			return "", errUnsupported{what: p.Type + " content"}
		}
		b.WriteString(p.Text)
	}
	return b.String(), nil
}

func openAIToLLM(body []byte) (*llm.Request, error) {
	var in oRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, invalid("request body is not a chat completions request: " + err.Error())
	}
	req := &llm.Request{MaxTokens: in.MaxCompletionTokens, Effort: llm.Effort(in.ReasoningEffort)}
	if req.MaxTokens == 0 {
		req.MaxTokens = in.MaxTokens
	}
	var system []string
	add := func(role llm.Role, p llm.Part) {
		// Consecutive turns of one role become one message (tool results
		// after an assistant turn go back together).
		if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == role {
			req.Messages[n-1].Parts = append(req.Messages[n-1].Parts, p)
			return
		}
		req.Messages = append(req.Messages, llm.Message{Role: role, Parts: []llm.Part{p}})
	}
	for i, m := range in.Messages {
		text, err := oText(m.Content)
		if err != nil {
			if _, ok := err.(errUnsupported); ok {
				return nil, err
			}
			return nil, invalid("messages[" + itoa(i) + "].content: " + err.Error())
		}
		switch m.Role {
		case "system", "developer":
			system = append(system, text)
		case "user":
			add(llm.RoleUser, llm.Part{Kind: llm.PartText, Text: text})
		case "assistant":
			if text != "" {
				add(llm.RoleAssistant, llm.Part{Kind: llm.PartText, Text: text})
			}
			for _, tc := range m.ToolCalls {
				args := json.RawMessage(tc.Function.Arguments)
				if len(bytes.TrimSpace(args)) == 0 {
					args = json.RawMessage(`{}`)
				} else if !json.Valid(args) {
					return nil, invalid("tool call " + tc.ID + " has arguments that are not JSON")
				}
				add(llm.RoleAssistant, llm.Part{Kind: llm.PartToolCall, ToolCall: &llm.ToolCall{ID: tc.ID, Name: tc.Function.Name, Input: args}})
			}
		case "tool":
			add(llm.RoleUser, llm.Part{Kind: llm.PartToolResult, ToolResult: &llm.ToolResult{CallID: m.ToolCallID, Content: text}})
		default:
			return nil, invalid("messages[" + itoa(i) + "]: unknown role " + m.Role)
		}
	}
	req.System = strings.Join(system, "\n\n")
	for _, t := range in.Tools {
		if t.Type != "function" {
			return nil, errUnsupported{what: "tool type " + t.Type}
		}
		req.Tools = append(req.Tools, llm.ToolSpec{Name: t.Function.Name, Description: t.Function.Description, Schema: schemaOrEmpty(t.Function.Parameters)})
	}
	return req, nil
}

// --- running a translated call ---

// renderer writes a pkg/llm response in one API format.
type renderer interface {
	start(cw *commitWriter, id, ref string) error
	text(cw *commitWriter, s string) error
	finish(cw *commitWriter, resp *llm.Response) error
	streamError(cw *commitWriter, err error)
	whole(resp *llm.Response, id, ref string) any
}

func (h *handler) translated(ctx context.Context, ref string, req *llm.Request, stream bool, cw *commitWriter, rd renderer) (result, error) {
	m, err := h.d.Upstream.Model(ref)
	if err != nil {
		return result{}, err
	}
	if len(req.Tools) > 0 && !m.Capabilities().Tools {
		return result{}, errUnsupported{what: "tools"}
	}
	id := newID()
	started := false
	var werr error
	var onEvent func(llm.Event)
	if stream {
		onEvent = func(e llm.Event) {
			if e.Kind != llm.EventText || e.Text == "" || werr != nil {
				return
			}
			if !started {
				started = true
				cw.commit(http.StatusOK, "text/event-stream; charset=utf-8", ref)
				if werr = rd.start(cw, id, ref); werr != nil {
					return
				}
			}
			werr = rd.text(cw, e.Text)
		}
	}
	resp, err := m.Generate(ctx, req, onEvent)
	var out result
	if resp != nil {
		out.usage = resp.Usage
	}
	if err != nil {
		if started {
			rd.streamError(cw, err)
		}
		return out, err
	}
	if werr != nil {
		return out, werr
	}
	out.completion = resp.Message.Text()
	if !stream {
		b, err := json.Marshal(rd.whole(resp, id, ref))
		if err != nil {
			return out, err
		}
		cw.commit(http.StatusOK, "application/json", ref)
		return out, cw.write(b)
	}
	if !started {
		cw.commit(http.StatusOK, "text/event-stream; charset=utf-8", ref)
		if err := rd.start(cw, id, ref); err != nil {
			return out, err
		}
	}
	return out, rd.finish(cw, resp)
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func itoa(i int) string { return strconv.Itoa(i) }

// --- Anthropic rendering ---

type anthropicRenderer struct{ textOpen *bool }

func newAnthropicRenderer() anthropicRenderer { return anthropicRenderer{textOpen: new(bool)} }

func anthropicStop(s llm.StopReason) string {
	switch s {
	case llm.StopToolUse:
		return "tool_use"
	case llm.StopMaxTokens:
		return "max_tokens"
	case llm.StopRefusal:
		return "refusal"
	}
	return "end_turn"
}

func anthropicUsageOf(u llm.Usage) map[string]int64 {
	return map[string]int64{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
		"cache_read_input_tokens": u.CacheReadTokens, "cache_creation_input_tokens": u.CacheWriteTokens}
}

func (r anthropicRenderer) start(cw *commitWriter, id, ref string) error {
	return writeSSE(cw, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_gw_" + id, "type": "message", "role": "assistant", "model": ref, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int64{"input_tokens": 0, "output_tokens": 0}}})
}

func (r anthropicRenderer) text(cw *commitWriter, s string) error {
	if !*r.textOpen {
		*r.textOpen = true
		if err := writeSSE(cw, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}}); err != nil {
			return err
		}
	}
	return writeSSE(cw, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "text_delta", "text": s}})
}

func (r anthropicRenderer) finish(cw *commitWriter, resp *llm.Response) error {
	idx := 0
	if *r.textOpen {
		if err := writeSSE(cw, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}); err != nil {
			return err
		}
		idx = 1
	} else if t := resp.Message.Text(); t != "" {
		if err := r.text(cw, t); err != nil {
			return err
		}
		if err := writeSSE(cw, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}); err != nil {
			return err
		}
		idx = 1
	}
	for _, tc := range resp.Message.ToolCalls() {
		if err := writeSSE(cw, "content_block_start", map[string]any{"type": "content_block_start", "index": idx,
			"content_block": map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": map[string]any{}}}); err != nil {
			return err
		}
		if err := writeSSE(cw, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(tc.Input)}}); err != nil {
			return err
		}
		if err := writeSSE(cw, "content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
			return err
		}
		idx++
	}
	if err := writeSSE(cw, "message_delta", map[string]any{"type": "message_delta",
		"delta": map[string]any{"stop_reason": anthropicStop(resp.Stop), "stop_sequence": nil}, "usage": anthropicUsageOf(resp.Usage)}); err != nil {
		return err
	}
	return writeSSE(cw, "message_stop", map[string]any{"type": "message_stop"})
}

func (r anthropicRenderer) streamError(cw *commitWriter, err error) {
	_ = writeSSE(cw, "error", map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": err.Error()}})
}

func (r anthropicRenderer) whole(resp *llm.Response, id, ref string) any {
	content := []any{}
	if t := resp.Message.Text(); t != "" {
		content = append(content, map[string]any{"type": "text", "text": t})
	}
	for _, tc := range resp.Message.ToolCalls() {
		content = append(content, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": tc.Input})
	}
	return map[string]any{"id": "msg_gw_" + id, "type": "message", "role": "assistant", "model": ref, "content": content,
		"stop_reason": anthropicStop(resp.Stop), "stop_sequence": nil, "usage": anthropicUsageOf(resp.Usage)}
}

// --- OpenAI rendering ---

type openAIRenderer struct {
	includeUsage bool
	created      int64
	id, ref      *string
}

func newOpenAIRenderer(includeUsage bool) openAIRenderer {
	return openAIRenderer{includeUsage: includeUsage, created: time.Now().Unix(), id: new(string), ref: new(string)}
}

func openAIFinish(s llm.StopReason) string {
	switch s {
	case llm.StopToolUse:
		return "tool_calls"
	case llm.StopMaxTokens:
		return "length"
	case llm.StopRefusal:
		return "content_filter"
	}
	return "stop"
}

func openAIUsageOf(u llm.Usage) map[string]any {
	prompt := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
	return map[string]any{"prompt_tokens": prompt, "completion_tokens": u.OutputTokens, "total_tokens": prompt + u.OutputTokens,
		"prompt_tokens_details": map[string]int64{"cached_tokens": u.CacheReadTokens}}
}

func (r openAIRenderer) chunk(delta map[string]any, finish any) map[string]any {
	return map[string]any{"id": "chatcmpl-gw-" + *r.id, "object": "chat.completion.chunk", "created": r.created, "model": *r.ref,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
}

func (r openAIRenderer) start(cw *commitWriter, id, ref string) error {
	*r.id, *r.ref = id, ref
	return writeSSE(cw, "", r.chunk(map[string]any{"role": "assistant", "content": ""}, nil))
}

func (r openAIRenderer) text(cw *commitWriter, s string) error {
	return writeSSE(cw, "", r.chunk(map[string]any{"content": s}, nil))
}

func openAIToolCalls(resp *llm.Response, withIndex bool) []any {
	var out []any
	for i, tc := range resp.Message.ToolCalls() {
		c := map[string]any{"id": tc.ID, "type": "function", "function": map[string]any{"name": tc.Name, "arguments": string(tc.Input)}}
		if withIndex {
			c["index"] = i
		}
		out = append(out, c)
	}
	return out
}

func (r openAIRenderer) finish(cw *commitWriter, resp *llm.Response) error {
	if calls := openAIToolCalls(resp, true); len(calls) > 0 {
		if err := writeSSE(cw, "", r.chunk(map[string]any{"tool_calls": calls}, nil)); err != nil {
			return err
		}
	}
	if err := writeSSE(cw, "", r.chunk(map[string]any{}, openAIFinish(resp.Stop))); err != nil {
		return err
	}
	if r.includeUsage {
		if err := writeSSE(cw, "", map[string]any{"id": "chatcmpl-gw-" + *r.id, "object": "chat.completion.chunk", "created": r.created,
			"model": *r.ref, "choices": []any{}, "usage": openAIUsageOf(resp.Usage)}); err != nil {
			return err
		}
	}
	if err := cw.write([]byte("data: [DONE]\n\n")); err != nil {
		return err
	}
	cw.flush()
	return nil
}

func (r openAIRenderer) streamError(cw *commitWriter, err error) {
	_ = writeSSE(cw, "", map[string]any{"error": map[string]any{"message": err.Error(), "type": "api_error"}})
}

func (r openAIRenderer) whole(resp *llm.Response, id, ref string) any {
	msg := map[string]any{"role": "assistant", "content": nil}
	if t := resp.Message.Text(); t != "" {
		msg["content"] = t
	}
	if calls := openAIToolCalls(resp, false); len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	return map[string]any{"id": "chatcmpl-gw-" + id, "object": "chat.completion", "created": r.created, "model": ref,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": openAIFinish(resp.Stop)}},
		"usage": openAIUsageOf(resp.Usage)}
}
