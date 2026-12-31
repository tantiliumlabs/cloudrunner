package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
)

// AnthropicConfig configures one Claude model.
type AnthropicConfig struct {
	Model   string // e.g. "claude-sonnet-5-5"
	APIKey  string // default key; Request.Keys["anthropic"] overrides per call
	BaseURL string // empty for the public API
	Options []option.RequestOption
}

// Anthropic is a Claude model on the Messages API.
type Anthropic struct {
	client anthropic.Client
	model  string
	// fallback turns on the server-side refusal fallback, which re-serves a
	// declined request on a fallback model inside the same call. Only the
	// public API offers it.
	fallback bool
}

// NewAnthropic builds a Claude model. Calls always stream, so long answers
// never hit a request timeout.
func NewAnthropic(c AnthropicConfig) *Anthropic {
	opts := []option.RequestOption{
		option.WithMaxRetries(3), // SDK backoff covers 408/409/429/5xx
		option.WithRequestTimeout(10 * time.Minute),
	}
	if c.APIKey != "" {
		opts = append(opts, option.WithAPIKey(c.APIKey))
	}
	if c.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(c.BaseURL))
	}
	opts = append(opts, c.Options...)
	return &Anthropic{client: anthropic.NewClient(opts...), model: c.Model, fallback: c.BaseURL == ""}
}

func (a *Anthropic) Name() string { return "anthropic/" + a.model }

func (a *Anthropic) Capabilities() Capabilities {
	return Capabilities{Tools: true, Thinking: true, Caching: true}
}

func (a *Anthropic) Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error) {
	msgs, err := withDocuments(ctx, req.Messages, nil)
	if err != nil {
		return nil, err
	}
	call := *req
	call.Messages = msgs
	params := a.params(&call)
	var opts []option.RequestOption
	if key := req.Keys["anthropic"]; key != "" {
		opts = append(opts, option.WithAPIKey(key))
	}
	if a.fallback && (strings.HasPrefix(a.model, "claude-opus-5-5") || strings.HasPrefix(a.model, "claude-sonnet-5-5")) {
		opts = append(opts,
			option.WithHeaderAdd("anthropic-beta", "server-side-fallback-2026-07-01"),
			option.WithJSONSet("fallbacks", "default"),
		)
	}

	stream := a.client.Messages.NewStreaming(ctx, params, opts...)
	defer func() { _ = stream.Close() }()
	msg := anthropic.Message{}
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return a.partial(&msg), &ProviderError{Provider: "anthropic", Err: err}
		}
		if onEvent == nil {
			continue
		}
		if e, ok := ev.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			switch d := e.Delta.AsAny().(type) {
			case anthropic.TextDelta:
				if d.Text != "" {
					onEvent(Event{Kind: EventText, Text: d.Text})
				}
			case anthropic.ThinkingDelta:
				if d.Thinking != "" {
					onEvent(Event{Kind: EventThinking, Text: d.Thinking})
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return a.partial(&msg), anthropicError(err)
	}
	return a.response(&msg), nil
}

func anthropicError(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return &ProviderError{Provider: "anthropic", Status: apiErr.StatusCode,
			Retryable: retryableStatus(apiErr.StatusCode) || AccountError(apiErr.StatusCode, err.Error()), Err: err}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// Transport failures (DNS, reset connections) are worth another model.
	return &ProviderError{Provider: "anthropic", Retryable: true, Err: err}
}

// partial reports the usage of a call that failed part-way, or nil if nothing
// arrived.
func (a *Anthropic) partial(msg *anthropic.Message) *Response {
	if msg.Usage.InputTokens == 0 && msg.Usage.OutputTokens == 0 {
		return nil
	}
	return &Response{Usage: anthropicUsage(msg.Usage), Stop: StopOther}
}

func anthropicUsage(u anthropic.Usage) Usage {
	return Usage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
}

func (a *Anthropic) response(msg *anthropic.Message) *Response {
	out := Message{Role: RoleAssistant}
	for _, block := range msg.Content {
		switch b := block.AsAny().(type) {
		case anthropic.TextBlock:
			out.Parts = append(out.Parts, Part{Kind: PartText, Text: b.Text})
		case anthropic.ToolUseBlock:
			input := b.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			out.Parts = append(out.Parts, Part{Kind: PartToolCall, ToolCall: &ToolCall{ID: b.ID, Name: b.Name, Input: input}})
		}
	}
	// Keep the exact blocks (thinking signatures included) for replay to this
	// same model on the next turn of a tool loop.
	out.Native = &Native{Provider: "anthropic", Model: a.model, Value: msg.ToParam()}

	stop := StopOther
	switch msg.StopReason {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence:
		stop = StopEnd
	case anthropic.StopReasonToolUse:
		stop = StopToolUse
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		stop = StopMaxTokens
	case anthropic.StopReasonRefusal:
		stop = StopRefusal
	}
	return &Response{Message: out, Stop: stop, Usage: anthropicUsage(msg.Usage)}
}

func (a *Anthropic) params(req *Request) anthropic.MessageNewParams {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	p := anthropic.MessageNewParams{
		Model:     anthropic.Model(a.model),
		MaxTokens: maxTokens,
		Messages:  a.messages(req.Messages),
	}
	if req.System != "" {
		p.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	if req.Thinking {
		// Adaptive thinking; "summarized" makes the reasoning visible, which
		// current models omit by default.
		p.Thinking = anthropic.ThinkingConfigParamUnion{
			OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{Display: anthropic.ThinkingConfigAdaptiveDisplaySummarized},
		}
	}
	if req.Effort != EffortDefault {
		p.OutputConfig = anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffort(req.Effort)}
	}
	if req.Cache {
		p.CacheControl = anthropic.NewCacheControlEphemeralParam()
	}
	for _, spec := range req.Tools {
		p.Tools = append(p.Tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        spec.Name,
			Description: param.NewOpt(spec.Description),
			InputSchema: inputSchema(spec.Schema),
		}})
	}
	return p
}

// inputSchema converts a JSON Schema object into the SDK's schema param,
// keeping every keyword beyond properties and required as an extra field.
func inputSchema(raw json.RawMessage) anthropic.ToolInputSchemaParam {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return anthropic.ToolInputSchemaParam{Properties: map[string]any{}}
	}
	s := anthropic.ToolInputSchemaParam{Properties: m["properties"]}
	if s.Properties == nil {
		s.Properties = map[string]any{}
	}
	if req, ok := m["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				s.Required = append(s.Required, name)
			}
		}
	}
	extra := map[string]any{}
	for k, v := range m {
		switch k {
		case "type", "properties", "required", "$schema", "$id":
		default:
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		s.ExtraFields = extra
	}
	return s
}

func (a *Anthropic) messages(msgs []Message) []anthropic.MessageParam {
	out := make([]anthropic.MessageParam, 0, len(msgs))
	for _, m := range msgs {
		if m.Native != nil && m.Native.Provider == "anthropic" && m.Native.Model == a.model {
			if p, ok := m.Native.Value.(anthropic.MessageParam); ok {
				out = append(out, p)
				continue
			}
		}
		var blocks []anthropic.ContentBlockParamUnion
		for _, part := range m.Parts {
			switch part.Kind {
			case PartText:
				if part.Text != "" {
					blocks = append(blocks, anthropic.NewTextBlock(part.Text))
				}
			case PartDocument:
				block := anthropic.NewDocumentBlock(anthropic.Base64PDFSourceParam{Data: base64.StdEncoding.EncodeToString(part.Document.Data)})
				if part.Document.Title != "" {
					block.OfDocument.Title = param.NewOpt(part.Document.Title)
				}
				blocks = append(blocks, block)
			case PartToolCall:
				input := part.ToolCall.Input
				if len(input) == 0 {
					input = json.RawMessage(`{}`)
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(part.ToolCall.ID, input, part.ToolCall.Name))
			case PartToolResult:
				r := part.ToolResult
				blocks = append(blocks, anthropic.NewToolResultBlock(r.CallID, r.Content, r.IsError))
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if m.Role == RoleAssistant {
			out = append(out, anthropic.NewAssistantMessage(blocks...))
		} else {
			out = append(out, anthropic.NewUserMessage(blocks...))
		}
	}
	return out
}
