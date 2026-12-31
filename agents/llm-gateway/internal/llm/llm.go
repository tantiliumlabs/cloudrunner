// Package llm is the model gateway: one interface for every language model the
// platform calls, whether it is Claude, OpenAI or a local model served behind an
// OpenAI-compatible endpoint (vLLM, Ollama, LM Studio).
//
// Callers build a Request against a Tier ("fast", "standard", "deep") rather
// than a model ID, and a Router maps each tier to an ordered list of model
// references such as "anthropic/claude-sonnet-5-5" or "local/qwen3-32b". The
// router falls back down that list when a provider is unavailable, checks a
// caller-supplied budget before each call and reports usage after it.
//
// Tools are provider-neutral too (see Tool and NewTool), and RunLoop runs the
// tool-use loop on top of any Model, so an agent works unchanged on any
// provider that supports tool calling.
//
// Canonical source: pkg/llm. Services vendor a copy under internal/llm via
// scripts/sync-shared-packages.sh, and each service's CI fails if its copy
// drifts. Edit this directory, never a copy.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Tier names a class of model by capability and cost, not by vendor.
type Tier string

const (
	TierFast     Tier = "fast"     // cheap, quick: classification, triage, short summaries
	TierStandard Tier = "standard" // default for agents and tool use
	TierDeep     Tier = "deep"     // hardest reasoning: root cause, planning
)

// Effort is a hint for how much reasoning a call deserves. Adapters map it to
// the provider's own control where one exists and ignore it otherwise.
type Effort string

const (
	EffortDefault Effort = ""
	EffortLow     Effort = "low"
	EffortMedium  Effort = "medium"
	EffortHigh    Effort = "high"
)

// Role of a message in a conversation.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// PartKind is the kind of one piece of message content.
type PartKind string

const (
	PartText       PartKind = "text"
	PartToolCall   PartKind = "tool_call"
	PartToolResult PartKind = "tool_result"
	PartDocument   PartKind = "document"
)

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolResult answers one ToolCall.
type ToolResult struct {
	CallID  string `json:"call_id"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

// Part is one piece of message content.
type Part struct {
	Kind       PartKind    `json:"kind"`
	Text       string      `json:"text,omitempty"`
	ToolCall   *ToolCall   `json:"tool_call,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	Document   *Document   `json:"document,omitempty"`
}

// Native is a provider's own encoding of an assistant turn. Some providers
// require parts of a turn to be sent back exactly as they were produced (for
// Claude, signed thinking blocks inside a tool loop). An adapter replays Native
// only when Provider and Model match the model being called; any other model
// gets the neutral Parts, so a conversation can still move between providers.
type Native struct {
	Provider string
	Model    string
	Value    any
}

// Message is one turn of a conversation.
type Message struct {
	Role   Role    `json:"role"`
	Parts  []Part  `json:"parts"`
	Native *Native `json:"-"`
}

// UserText builds a user message holding one text part.
func UserText(s string) Message {
	return Message{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: s}}}
}

// Text concatenates the text parts of a message.
func (m Message) Text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Kind == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// ToolCalls returns the tool calls in a message, in order.
func (m Message) ToolCalls() []ToolCall {
	var out []ToolCall
	for _, p := range m.Parts {
		if p.Kind == PartToolCall && p.ToolCall != nil {
			out = append(out, *p.ToolCall)
		}
	}
	return out
}

// ToolSpec is what a model sees of a tool.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"` // JSON Schema for the input object
}

// Request is one model call.
type Request struct {
	// Model pins an exact model reference ("provider/model"). Leave it empty
	// and set Tier to let the router choose.
	Model string
	Tier  Tier

	System    string
	Messages  []Message
	Tools     []ToolSpec
	MaxTokens int64
	Effort    Effort

	// Thinking asks for visible reasoning where the provider supports it.
	Thinking bool
	// Cache asks the provider to cache the stable prefix (system prompt and
	// tools) where it supports explicit caching.
	Cache bool

	// Keys overrides credentials per provider for this call, for example a
	// tenant's own Anthropic key: {"anthropic": "sk-ant-..."}.
	Keys map[string]string
	// Tenant labels the call for budgets and metering. Empty for platform calls.
	Tenant string
}

// StopReason says why a model stopped generating.
type StopReason string

const (
	StopEnd       StopReason = "end"
	StopToolUse   StopReason = "tool_use"
	StopMaxTokens StopReason = "max_tokens"
	StopRefusal   StopReason = "refusal"
	StopOther     StopReason = "other"
)

// Usage counts tokens for one or more calls.
type Usage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

// Add returns the sum of two usages.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		InputTokens:      u.InputTokens + o.InputTokens,
		OutputTokens:     u.OutputTokens + o.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens + o.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens + o.CacheWriteTokens,
	}
}

// Total is every token billed, input side (including cache reads and writes)
// plus output.
func (u Usage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Response is the result of one model call.
type Response struct {
	Message Message
	Stop    StopReason
	Usage   Usage
	Model   string // the model reference that actually served the call
}

// EventKind is the kind of a streamed event.
type EventKind string

const (
	EventText     EventKind = "text"
	EventThinking EventKind = "thinking"
)

// Event is an incremental piece of a response, streamed while it is generated.
type Event struct {
	Kind EventKind
	Text string
}

// Capabilities describes what a model supports.
type Capabilities struct {
	Tools    bool // tool calling
	Thinking bool // visible reasoning
	Caching  bool // explicit prompt caching
}

// Model is one callable model. Generate streams events to onEvent (which may
// be nil) and returns the complete response.
type Model interface {
	Name() string // the model reference, "provider/model"
	Capabilities() Capabilities
	Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error)
}

// ProviderError is a failed call. Retryable means another model may succeed
// where this one failed (rate limit, overload, outage), so a router can fall
// back; it is false for errors the next model would repeat (a bad request).
type ProviderError struct {
	Provider  string
	Status    int
	Retryable bool
	Err       error
}

func (e *ProviderError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("%s: status %d: %v", e.Provider, e.Status, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Provider, e.Err)
}

func (e *ProviderError) Unwrap() error { return e.Err }

// retryableStatus reports whether an HTTP status means "try elsewhere".
func retryableStatus(status int) bool {
	return status == 408 || status == 409 || status == 429 || status >= 500
}

// IsRetryable reports whether err allows falling back to another model.
func IsRetryable(err error) bool {
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe.Retryable
	}
	return false
}

// ErrNoModel means a request named no model and its tier has none configured.
var ErrNoModel = errors.New("llm: no model configured for this request")

// SplitRef splits "provider/model" into its parts. A bare model ID is taken to
// be an Anthropic model, which keeps older single-ID settings working.
func SplitRef(ref string) (provider, model string) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "/"); i > 0 {
		return ref[:i], ref[i+1:]
	}
	return "anthropic", ref
}
