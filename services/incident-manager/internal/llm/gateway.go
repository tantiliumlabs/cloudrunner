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
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultGatewayTokenFile is where a pod's projected service-account token
// for the gateway (audience llm-gateway) is mounted.
const DefaultGatewayTokenFile = "/var/run/secrets/tokens/llm-gateway/token"

// CallLabels say who a gateway call is for, for metering and caps. Empty
// fields are left out.
type CallLabels struct {
	Tenant string // overrides Request.Tenant when set
	Agent  string
	Run    string
	Kind   string // run, chat, service or eval
	// RunMaxCostUSD and RunMaxTokens are the run's limits; the gateway
	// refuses a call once the run's metered calls have reached either.
	RunMaxCostUSD float64
	RunMaxTokens  int64
}

// GatewayConfig configures the client for llm-gateway.
type GatewayConfig struct {
	// URL is the gateway's root, e.g. http://llm-gateway.kubeopera-core:8119.
	URL string
	// Token is a fixed caller token (tests, local runs). When empty the token
	// is read from TokenFile, which the kubelet rotates.
	Token     string
	TokenFile string
	// Agent is sent as X-Agent-ID when Labels gives none: the calling
	// service's name, so its spend shows under it.
	Agent string
	// Labels, if set, adds per-call identity from the context.
	Labels func(ctx context.Context) CallLabels
	// Documents loads a document that a message carries by reference only.
	Documents DocumentLoader
	Client    *http.Client
}

// Gateway is a Model served by llm-gateway's Anthropic-format /v1/messages.
// The gateway chooses the provider, holds the keys, falls back between
// models, meters usage and enforces caps, so this client needs none of that.
// A request's Model (a pinned "provider/model") or Tier (an alias) is sent
// as the model name.
type Gateway struct {
	cfg    GatewayConfig
	client *http.Client
	sleep  func(context.Context, time.Duration) error

	mu      sync.Mutex
	token   string
	tokenAt time.Time
}

// NewGateway builds the client.
func NewGateway(c GatewayConfig) *Gateway {
	c.URL = strings.TrimRight(c.URL, "/")
	if c.TokenFile == "" {
		c.TokenFile = DefaultGatewayTokenFile
	}
	client := c.Client
	if client == nil {
		// No overall timeout: answers stream for minutes. The context bounds
		// each call.
		client = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 5 * time.Minute,
		}}
	}
	return &Gateway{cfg: c, client: client, sleep: sleepFor}
}

// GatewayFromEnv builds the client from LLM_GATEWAY_URL,
// LLM_GATEWAY_TOKEN_FILE and LLM_GATEWAY_AGENT_ID (else AI_USAGE_SOURCE), or
// returns nil when LLM_GATEWAY_URL is unset.
func GatewayFromEnv(getenv func(string) string) *Gateway {
	url := strings.TrimSpace(getenv("LLM_GATEWAY_URL"))
	if url == "" {
		return nil
	}
	agent := strings.TrimSpace(getenv("LLM_GATEWAY_AGENT_ID"))
	if agent == "" {
		agent = strings.TrimSpace(getenv("AI_USAGE_SOURCE"))
	}
	return NewGateway(GatewayConfig{URL: url, TokenFile: strings.TrimSpace(getenv("LLM_GATEWAY_TOKEN_FILE")), Agent: agent})
}

// WithLabels sets the per-call identity hook and returns g.
func (g *Gateway) WithLabels(f func(ctx context.Context) CallLabels) *Gateway {
	g.cfg.Labels = f
	return g
}

// WithDocuments sets the loader for documents carried by reference and
// returns g.
func (g *Gateway) WithDocuments(load DocumentLoader) *Gateway {
	g.cfg.Documents = load
	return g
}

func (g *Gateway) Name() string { return "gateway" }

func (g *Gateway) Capabilities() Capabilities {
	return Capabilities{Tools: true, Thinking: true, Caching: true}
}

// callerToken returns the caller token, re-reading the file once a minute.
func (g *Gateway) callerToken() (string, error) {
	if g.cfg.Token != "" {
		return g.cfg.Token, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token != "" && time.Since(g.tokenAt) < time.Minute {
		return g.token, nil
	}
	raw, err := os.ReadFile(g.cfg.TokenFile)
	if err != nil {
		if g.token != "" {
			return g.token, nil // keep the last one; the kubelet rewrites it in place
		}
		return "", fmt.Errorf("llm gateway token: %w", err)
	}
	g.token, g.tokenAt = strings.TrimSpace(string(raw)), time.Now()
	return g.token, nil
}

// Alias is one of the gateway's aliases and the models behind it, primary
// first.
type Alias struct {
	Name   string
	Models []string
}

// Aliases lists the gateway's aliases (GET /v1/models).
func (g *Gateway) Aliases(ctx context.Context) ([]Alias, error) {
	token, err := g.callerToken()
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.URL+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.client.Do(hr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, gatewayError(resp)
	}
	var v struct {
		Data []struct {
			ID     string   `json:"id"`
			Models []string `json:"models"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil {
		return nil, fmt.Errorf("llm gateway models: %w", err)
	}
	out := make([]Alias, 0, len(v.Data))
	for _, d := range v.Data {
		out = append(out, Alias{Name: d.ID, Models: d.Models})
	}
	return out, nil
}

// alias is the model name sent: a pinned reference or the tier.
func alias(req *Request) string {
	if req.Model != "" {
		return normalizeRef(req.Model)
	}
	if req.Tier != "" {
		return string(req.Tier)
	}
	return string(TierStandard)
}

func (g *Gateway) Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error) {
	msgs, err := withDocuments(ctx, req.Messages, g.cfg.Documents)
	if err != nil {
		return nil, err
	}
	call := *req
	call.Messages = msgs
	body, err := json.Marshal(gatewayBody(&call))
	if err != nil {
		return nil, err
	}
	token, err := g.callerToken()
	if err != nil {
		return nil, &ProviderError{Provider: "gateway", Err: err}
	}
	labels := CallLabels{}
	if g.cfg.Labels != nil {
		labels = g.cfg.Labels(ctx)
	}
	if labels.Tenant == "" {
		labels.Tenant = req.Tenant
	}
	if labels.Agent == "" {
		labels.Agent = g.cfg.Agent
	}
	resp, err := g.post(ctx, body, token, labels)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, gatewayError(resp)
	}
	return readGatewayStream(resp.Body, resp.Header.Get("X-LLM-Model"), onEvent)
}

// post sends the call, repeating only when the gateway itself could not be
// reached (a restarting pod); the gateway does its own retries and fallback.
func (g *Gateway) post(ctx context.Context, body []byte, token string, l CallLabels) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := g.sleep(ctx, time.Duration(500<<(attempt-1))*time.Millisecond); err != nil {
				return nil, err
			}
		}
		hr, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("Accept", "text/event-stream")
		hr.Header.Set("anthropic-version", "2023-06-01")
		hr.Header.Set("Authorization", "Bearer "+token)
		hdr := map[string]string{"X-Tenant-ID": l.Tenant, "X-Agent-ID": l.Agent, "X-Run-ID": l.Run, "X-Usage-Kind": l.Kind}
		if l.RunMaxCostUSD > 0 {
			hdr["X-Run-Max-Cost-USD"] = strconv.FormatFloat(l.RunMaxCostUSD, 'f', -1, 64)
		}
		if l.RunMaxTokens > 0 {
			hdr["X-Run-Max-Tokens"] = strconv.FormatInt(l.RunMaxTokens, 10)
		}
		for k, v := range hdr {
			if v != "" {
				hr.Header.Set(k, v)
			}
		}
		resp, err := g.client.Do(hr)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		// 502 and 504 come from a proxy in front of a gateway that is gone,
		// not from the gateway, which answers in JSON.
		if (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout) &&
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			continue
		}
		return resp, nil
	}
	return nil, &ProviderError{Provider: "gateway", Retryable: true, Err: lastErr}
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// gatewayError turns an error answer into an error. A spent cap wraps
// ErrBudgetExceeded, so callers can tell it apart.
func gatewayError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var v struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &v) == nil && v.Error.Message != "" {
		msg = v.Error.Message
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	err := errors.New(msg)
	retry := retryableStatus(resp.StatusCode)
	switch {
	case v.Error.Type == "run_limit_exceeded":
		err, retry = fmt.Errorf("%w: %s", ErrRunLimit, msg), false
	case resp.StatusCode == http.StatusPaymentRequired:
		err = fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
	case v.Error.Type == "quota_exceeded":
		err, retry = fmt.Errorf("%w: %s", ErrQuotaExceeded, msg), false
	}
	return &ProviderError{Provider: "gateway", Status: resp.StatusCode, Retryable: retry, Err: err}
}

// ErrRunLimit: the run has used the tokens or spend its agent allows.
var ErrRunLimit = errors.New("llm: run limit reached")

// ErrBudgetExceeded: the tenant (or the platform) has spent its monthly AI
// cap.
var ErrBudgetExceeded = errors.New("llm: monthly AI spending limit reached")

// ErrQuotaExceeded: the tenant has used its quota on the platform's shared
// provider key.
var ErrQuotaExceeded = errors.New("llm: AI usage quota exceeded")

// GatewayMessage returns the gateway's own message for an error meant for
// the person who made the call (a spent cap or quota, no key configured),
// and false for any other error.
func GatewayMessage(err error) (string, bool) {
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Provider != "gateway" {
		return "", false
	}
	switch {
	case pe.Status == http.StatusPaymentRequired, pe.Status == http.StatusForbidden, errors.Is(err, ErrQuotaExceeded):
		msg := pe.Err.Error()
		for _, prefix := range []string{ErrBudgetExceeded.Error() + ": ", ErrQuotaExceeded.Error() + ": ", ErrRunLimit.Error() + ": "} {
			msg = strings.TrimPrefix(msg, prefix)
		}
		return msg, true
	}
	return "", false
}

// gatewayBody renders req in the Anthropic Messages format.
func gatewayBody(req *Request) map[string]any {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	b := map[string]any{
		"model":      alias(req),
		"max_tokens": maxTokens,
		"stream":     true,
		"messages":   gatewayMessages(req.Messages),
	}
	if req.System != "" {
		b["system"] = []map[string]any{{"type": "text", "text": req.System}}
	}
	if req.Thinking {
		b["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
	}
	if req.Effort != EffortDefault {
		b["output_config"] = map[string]any{"effort": string(req.Effort)}
	}
	if req.Cache {
		b["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema := t.Schema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schema})
		}
		b["tools"] = tools
	}
	return b
}

func gatewayMessages(msgs []Message) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		// Replay the exact blocks (signed thinking included) the gateway sent
		// for this turn.
		if m.Native != nil && m.Native.Provider == "gateway" {
			if blocks, ok := m.Native.Value.([]json.RawMessage); ok && len(blocks) > 0 {
				out = append(out, map[string]any{"role": string(m.Role), "content": blocks})
				continue
			}
		}
		var blocks []map[string]any
		for _, p := range m.Parts {
			switch p.Kind {
			case PartText:
				if p.Text != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": p.Text})
				}
			case PartDocument:
				// []byte marshals to base64.
				blk := map[string]any{"type": "document", "source": map[string]any{
					"type": "base64", "media_type": p.Document.MediaType, "data": p.Document.Data}}
				if p.Document.Title != "" {
					blk["title"] = p.Document.Title
				}
				blocks = append(blocks, blk)
			case PartToolCall:
				input := p.ToolCall.Input
				if len(input) == 0 {
					input = json.RawMessage(`{}`)
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": p.ToolCall.ID, "name": p.ToolCall.Name, "input": input})
			case PartToolResult:
				r := p.ToolResult
				blk := map[string]any{"type": "tool_result", "tool_use_id": r.CallID, "content": r.Content}
				if r.IsError {
					blk["is_error"] = true
				}
				blocks = append(blocks, blk)
			}
		}
		if len(blocks) == 0 {
			continue
		}
		role := "user"
		if m.Role == RoleAssistant {
			role = "assistant"
		}
		out = append(out, map[string]any{"role": role, "content": blocks})
	}
	return out
}

// gatewayBlock is one content block being assembled from the stream.
type gatewayBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`

	partial strings.Builder // tool input JSON as it streams
}

// replay is the block as it is sent back on the next turn, or nil for a
// kind that is not replayed.
func (b *gatewayBlock) replay() json.RawMessage {
	var v any
	switch b.Type {
	case "text":
		v = map[string]any{"type": "text", "text": b.Text}
	case "tool_use":
		v = map[string]any{"type": "tool_use", "id": b.ID, "name": b.Name, "input": b.Input}
	case "thinking":
		v = map[string]any{"type": "thinking", "thinking": b.Thinking, "signature": b.Signature}
	case "redacted_thinking":
		v = map[string]any{"type": "redacted_thinking", "data": b.Data}
	default:
		return nil
	}
	enc, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return enc
}

type gatewayUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u *gatewayUsage) merge(o *gatewayUsage) {
	if o == nil {
		return
	}
	if o.InputTokens > 0 {
		u.InputTokens = o.InputTokens
	}
	if o.OutputTokens > 0 {
		u.OutputTokens = o.OutputTokens
	}
	if o.CacheReadInputTokens > 0 {
		u.CacheReadInputTokens = o.CacheReadInputTokens
	}
	if o.CacheCreationInputTokens > 0 {
		u.CacheCreationInputTokens = o.CacheCreationInputTokens
	}
}

func (u gatewayUsage) usage() Usage {
	return Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadInputTokens, CacheWriteTokens: u.CacheCreationInputTokens}
}

type gatewayEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Model string        `json:"model"`
		Usage *gatewayUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *gatewayBlock `json:"content_block"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *gatewayUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// readGatewayStream assembles an Anthropic event stream into a Response.
func readGatewayStream(body io.Reader, model string, onEvent func(Event)) (*Response, error) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	var blocks []*gatewayBlock
	var u gatewayUsage
	stopReason := ""
	done := false
	partial := func(err error) (*Response, error) {
		if u == (gatewayUsage{}) {
			return nil, err
		}
		return &Response{Usage: u.usage(), Stop: StopOther, Model: model}, err
	}
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var ev gatewayEvent
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &ev); err != nil {
			return partial(&ProviderError{Provider: "gateway", Err: fmt.Errorf("bad stream event: %w", err)})
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				u.merge(ev.Message.Usage)
				if model == "" {
					model = ev.Message.Model
				}
			}
		case "content_block_start":
			for len(blocks) <= ev.Index {
				blocks = append(blocks, nil)
			}
			if ev.ContentBlock != nil {
				b := *ev.ContentBlock
				if b.Type == "tool_use" {
					b.Input = nil // arrives as input_json_delta
				}
				blocks[ev.Index] = &b
			}
		case "content_block_delta":
			if ev.Index >= len(blocks) || blocks[ev.Index] == nil || ev.Delta == nil {
				continue
			}
			b := blocks[ev.Index]
			switch ev.Delta.Type {
			case "text_delta":
				b.Text += ev.Delta.Text
				if onEvent != nil && ev.Delta.Text != "" {
					onEvent(Event{Kind: EventText, Text: ev.Delta.Text})
				}
			case "thinking_delta":
				b.Thinking += ev.Delta.Thinking
				if onEvent != nil && ev.Delta.Thinking != "" {
					onEvent(Event{Kind: EventThinking, Text: ev.Delta.Thinking})
				}
			case "signature_delta":
				b.Signature += ev.Delta.Signature
			case "input_json_delta":
				b.partial.WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
			u.merge(ev.Usage)
		case "message_stop":
			done = true
		case "error":
			msg := "stream failed"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			retry := ev.Error != nil && (ev.Error.Type == "overloaded_error" || ev.Error.Type == "api_error" || ev.Error.Type == "rate_limit_error")
			return partial(&ProviderError{Provider: "gateway", Retryable: retry, Err: errors.New(msg)})
		}
	}
	if err := sc.Err(); err != nil {
		return partial(&ProviderError{Provider: "gateway", Retryable: true, Err: err})
	}
	if !done {
		return partial(&ProviderError{Provider: "gateway", Retryable: true, Err: errors.New("stream ended early")})
	}

	out := Message{Role: RoleAssistant}
	var raw []json.RawMessage
	for _, b := range blocks {
		if b == nil {
			continue
		}
		if b.Type == "tool_use" {
			b.Input = json.RawMessage(b.partial.String())
			if len(bytes.TrimSpace(b.Input)) == 0 {
				b.Input = json.RawMessage(`{}`)
			}
			if !json.Valid(b.Input) {
				return partial(&ProviderError{Provider: "gateway", Err: fmt.Errorf("tool %s: input is not JSON", b.Name)})
			}
		}
		switch b.Type {
		case "text":
			out.Parts = append(out.Parts, Part{Kind: PartText, Text: b.Text})
		case "tool_use":
			out.Parts = append(out.Parts, Part{Kind: PartToolCall, ToolCall: &ToolCall{ID: b.ID, Name: b.Name, Input: b.Input}})
		}
		if enc := b.replay(); enc != nil {
			raw = append(raw, enc)
		}
	}
	out.Native = &Native{Provider: "gateway", Model: model, Value: raw}

	stop := StopOther
	switch stopReason {
	case "end_turn", "stop_sequence":
		stop = StopEnd
	case "tool_use":
		stop = StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		stop = StopMaxTokens
	case "refusal":
		stop = StopRefusal
	}
	return &Response{Message: out, Stop: stop, Usage: u.usage(), Model: model}, nil
}
