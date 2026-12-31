package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// OpenAIConfig configures one model behind an OpenAI-compatible Chat
// Completions endpoint: OpenAI itself, or a local server such as vLLM, Ollama
// or LM Studio.
type OpenAIConfig struct {
	Provider string // reference prefix: "openai" or "local"
	Model    string
	APIKey   string // optional for local servers
	BaseURL  string // e.g. https://api.openai.com/v1 or http://ollama:11434/v1
	// MaxTokensField is the request field for the output limit. OpenAI's
	// current models want "max_completion_tokens"; most local servers take
	// "max_tokens" (the default).
	MaxTokensField string
	// SendReasoningEffort passes Request.Effort as reasoning_effort, for
	// models that accept it.
	SendReasoningEffort bool
	// NoTools marks a model without tool calling.
	NoTools    bool
	HTTPClient *http.Client
	MaxRetries int // attempts after the first, for 429/5xx before any output; default 2
}

// OpenAICompat is a model on an OpenAI-compatible endpoint.
type OpenAICompat struct {
	c OpenAIConfig
}

func NewOpenAICompat(c OpenAIConfig) *OpenAICompat {
	if c.Provider == "" {
		c.Provider = "openai"
	}
	if c.MaxTokensField == "" {
		c.MaxTokensField = "max_tokens"
	}
	if c.HTTPClient == nil {
		c.HTTPClient = &http.Client{Timeout: 10 * time.Minute}
	}
	if c.MaxRetries == 0 {
		c.MaxRetries = 2
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	return &OpenAICompat{c: c}
}

func (o *OpenAICompat) Name() string { return o.c.Provider + "/" + o.c.Model }

func (o *OpenAICompat) Capabilities() Capabilities {
	return Capabilities{Tools: !o.c.NoTools}
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    *string      `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u *oaUsage) usage() Usage {
	if u == nil {
		return Usage{}
	}
	cached := u.PromptTokensDetails.CachedTokens
	return Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached, OutputTokens: u.CompletionTokens}
}

type oaChunk struct {
	Choices []struct {
		Delta struct {
			Content          string       `json:"content"`
			ReasoningContent string       `json:"reasoning_content"` // vLLM / DeepSeek-style reasoning
			Reasoning        string       `json:"reasoning"`         // Ollama-style reasoning
			ToolCalls        []oaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *oaUsage `json:"usage"`
}

func strPtr(s string) *string { return &s }

func (o *OpenAICompat) body(req *Request) map[string]any {
	var msgs []oaMessage
	if req.System != "" {
		msgs = append(msgs, oaMessage{Role: "system", Content: strPtr(req.System)})
	}
	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			am := oaMessage{Role: "assistant"}
			if t := m.Text(); t != "" {
				am.Content = strPtr(t)
			}
			for _, c := range m.ToolCalls() {
				tc := oaToolCall{ID: c.ID, Type: "function"}
				tc.Function.Name = c.Name
				tc.Function.Arguments = string(c.Input)
				am.ToolCalls = append(am.ToolCalls, tc)
			}
			msgs = append(msgs, am)
			continue
		}
		// A user turn may mix text and tool results; tool results become
		// their own "tool" messages, which must directly follow the
		// assistant turn that asked for them.
		var text strings.Builder
		for _, p := range m.Parts {
			switch p.Kind {
			case PartToolResult:
				msgs = append(msgs, oaMessage{Role: "tool", ToolCallID: p.ToolResult.CallID, Content: strPtr(p.ToolResult.Content)})
			case PartText:
				text.WriteString(p.Text)
			}
		}
		if text.Len() > 0 {
			msgs = append(msgs, oaMessage{Role: "user", Content: strPtr(text.String())})
		}
	}
	body := map[string]any{
		"model":          o.c.Model,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		body[o.c.MaxTokensField] = req.MaxTokens
	}
	if o.c.SendReasoningEffort && req.Effort != EffortDefault {
		body["reasoning_effort"] = string(req.Effort)
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  json.RawMessage(t.Schema),
				},
			})
		}
		body["tools"] = tools
	}
	return body
}

func (o *OpenAICompat) Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error) {
	if HasDocument(req.Messages) {
		// Retryable, so the router tries a model that can read it.
		return nil, &ProviderError{Provider: o.c.Provider, Retryable: true, Err: ErrDocumentUnsupported}
	}
	payload, err := json.Marshal(o.body(req))
	if err != nil {
		return nil, err
	}
	key := o.c.APIKey
	if k := req.Keys[o.c.Provider]; k != "" {
		key = k
	}

	var resp *http.Response
	for attempt := 0; ; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.c.BaseURL+"/chat/completions", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if key != "" {
			httpReq.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err = o.c.HTTPClient.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt < o.c.MaxRetries {
				sleep(ctx, attempt)
				continue
			}
			return nil, &ProviderError{Provider: o.c.Provider, Retryable: true, Err: err}
		}
		if resp.StatusCode == http.StatusOK {
			break
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if retryableStatus(resp.StatusCode) && attempt < o.c.MaxRetries {
			sleep(ctx, attempt)
			continue
		}
		text := strings.TrimSpace(string(msg))
		return nil, &ProviderError{Provider: o.c.Provider, Status: resp.StatusCode,
			Retryable: retryableStatus(resp.StatusCode) || AccountError(resp.StatusCode, text), Err: errors.New(text)}
	}
	defer func() { _ = resp.Body.Close() }()
	return o.read(resp.Body, onEvent)
}

func sleep(ctx context.Context, attempt int) {
	t := time.NewTimer(time.Duration(500*(1<<attempt)) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// read assembles a streamed Chat Completions response.
func (o *OpenAICompat) read(body io.Reader, onEvent func(Event)) (*Response, error) {
	var (
		text   strings.Builder
		calls  = map[int]*oaToolCall{}
		finish string
		usage  *oaUsage
	)
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ch oaChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil, &ProviderError{Provider: o.c.Provider, Err: fmt.Errorf("bad stream chunk: %w", err)}
		}
		if ch.Usage != nil {
			usage = ch.Usage
		}
		for _, c := range ch.Choices {
			d := c.Delta
			if d.Content != "" {
				text.WriteString(d.Content)
				if onEvent != nil {
					onEvent(Event{Kind: EventText, Text: d.Content})
				}
			}
			if r := d.ReasoningContent + d.Reasoning; r != "" && onEvent != nil {
				onEvent(Event{Kind: EventThinking, Text: r})
			}
			for i, tc := range d.ToolCalls {
				idx := i
				if tc.Index != nil {
					idx = *tc.Index
				}
				cur := calls[idx]
				if cur == nil {
					cur = &oaToolCall{}
					calls[idx] = cur
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Function.Name += tc.Function.Name
				}
				cur.Function.Arguments += tc.Function.Arguments
			}
			if c.FinishReason != nil && *c.FinishReason != "" {
				finish = *c.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		partial := &Response{Usage: usage.usage(), Stop: StopOther}
		return partial, &ProviderError{Provider: o.c.Provider, Err: err}
	}

	out := Message{Role: RoleAssistant}
	if text.Len() > 0 {
		out.Parts = append(out.Parts, Part{Kind: PartText, Text: text.String()})
	}
	idxs := make([]int, 0, len(calls))
	for i := range calls {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	for n, i := range idxs {
		c := calls[i]
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", n) // some local servers omit IDs
		}
		args := strings.TrimSpace(c.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		out.Parts = append(out.Parts, Part{Kind: PartToolCall, ToolCall: &ToolCall{ID: id, Name: c.Function.Name, Input: json.RawMessage(args)}})
	}

	stop := StopOther
	switch finish {
	case "stop":
		stop = StopEnd
	case "tool_calls", "function_call":
		stop = StopToolUse
	case "length":
		stop = StopMaxTokens
	case "content_filter":
		stop = StopRefusal
	}
	// Some local servers report "stop" even when they emitted tool calls.
	if len(calls) > 0 && stop == StopEnd {
		stop = StopToolUse
	}
	// Invalid argument JSON would poison the transcript; drop the calls and
	// let the caller see a non-tool stop instead.
	for _, p := range out.Parts {
		if p.Kind == PartToolCall && !json.Valid(p.ToolCall.Input) {
			return &Response{Message: out, Stop: StopOther, Usage: usage.usage()},
				&ProviderError{Provider: o.c.Provider, Err: fmt.Errorf("model %s returned invalid tool arguments for %s", o.c.Model, p.ToolCall.Name)}
		}
	}
	return &Response{Message: out, Stop: stop, Usage: usage.usage()}, nil
}
