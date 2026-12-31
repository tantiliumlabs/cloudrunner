package http

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// messagesHead is the part of an Anthropic Messages request the gateway
// reads; the rest passes through untouched.
type messagesHead struct {
	Model     string `json:"model"`
	MaxTokens int64  `json:"max_tokens"`
	Stream    bool   `json:"stream"`
}

// messages serves POST /v1/messages, the Anthropic Messages API. Anthropic
// models get the request as sent (thinking signatures, caching and betas
// intact); other models get it translated.
func (h *handler) messages(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r, fmtAnthropic)
	if !ok {
		return
	}
	var head messagesHead
	if err := json.Unmarshal(body, &head); err != nil {
		badRequest(w, fmtAnthropic, "request body is not valid JSON: "+err.Error())
		return
	}
	call := callFrom(r, domain.OpChat, head.Model)
	fwd := http.Header{}
	fwd.Set("anthropic-version", firstNonEmpty(r.Header.Get("anthropic-version"), "2023-06-01"))
	if b := r.Header.Values("anthropic-beta"); len(b) > 0 {
		fwd["Anthropic-Beta"] = b
	}
	h.serve(w, r, fmtAnthropic, call, body, estimateTokens(body, head.MaxTokens), func(ctx context.Context, ref, key string, cw *commitWriter) (result, error) {
		provider, model := llm.SplitRef(ref)
		if provider == "anthropic" {
			return h.anthropicPassthrough(ctx, ref, model, key, fwd, body, head.Stream, cw)
		}
		req, err := anthropicToLLM(body)
		if err != nil {
			return result{}, err
		}
		req.Keys = map[string]string{provider: key}
		req.Tenant = call.Tenant
		return h.translated(ctx, ref, req, head.Stream, cw, newAnthropicRenderer())
	})
}

func (h *handler) anthropicPassthrough(ctx context.Context, ref, model, key string, hdr http.Header, body []byte, stream bool, cw *commitWriter) (result, error) {
	out, err := setModel(body, model, nil)
	if err != nil {
		return result{}, err
	}
	resp, err := h.d.Upstream.Post(ctx, "anthropic", "/v1/messages", key, hdr, out)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return result{}, newUpstreamError("anthropic", fmtAnthropic, resp)
	}
	if !stream || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return result{}, err
		}
		var msg anthropicMessage
		_ = json.Unmarshal(raw, &msg)
		cw.commit(http.StatusOK, "application/json", ref)
		return result{usage: msg.Usage.toLLM(), completion: msg.text()}, cw.write(raw)
	}
	return relayAnthropicStream(resp.Body, ref, cw)
}

type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u anthropicUsage) toLLM() llm.Usage {
	return llm.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadInputTokens, CacheWriteTokens: u.CacheCreationInputTokens}
}

// merge takes the counts a later event reports; message_delta repeats the
// cumulative output and, on newer API versions, the input counts.
func (u *anthropicUsage) merge(o anthropicUsage) {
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

type anthropicMessage struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage anthropicUsage `json:"usage"`
}

func (m anthropicMessage) text() string {
	var b strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// relayAnthropicStream copies Anthropic's event stream to the caller and
// reads usage from it. Events are held back until the first one that carries
// output, so an overload reported at the start still allows a fallback.
func relayAnthropicStream(body io.Reader, ref string, cw *commitWriter) (result, error) {
	br := bufio.NewReaderSize(body, 64<<10)
	var usage anthropicUsage
	var text strings.Builder
	var held [][]byte
	var midErr error // an error event after output reached the caller
	for {
		ev, err := readEvent(br)
		if err == io.EOF {
			if !cw.committed {
				return result{usage: usage.toLLM()}, &upstreamError{provider: "anthropic", status: http.StatusBadGateway, retryable: true, unhealthy: true, msg: "stream ended before any output"}
			}
			return result{usage: usage.toLLM(), completion: text.String()}, midErr
		}
		if err != nil {
			return result{usage: usage.toLLM(), completion: text.String()}, err
		}
		var data struct {
			Type    string `json:"type"`
			Message struct {
				Usage anthropicUsage `json:"usage"`
			} `json:"message"`
			Usage anthropicUsage `json:"usage"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(ev.data, &data)
		kind := firstNonEmpty(ev.event, data.Type)
		switch kind {
		case "message_start":
			usage.merge(data.Message.Usage)
		case "message_delta":
			usage.merge(data.Usage)
		case "content_block_delta":
			if data.Delta.Type == "text_delta" {
				text.WriteString(data.Delta.Text)
			}
		case "error":
			if !cw.committed {
				status := map[string]int{"overloaded_error": 529, "api_error": 500, "rate_limit_error": 429}[data.Error.Type]
				if status == 0 {
					status = http.StatusBadRequest
				}
				body, _ := json.Marshal(map[string]any{"type": "error", "error": data.Error})
				return result{usage: usage.toLLM()}, &upstreamError{provider: "anthropic", status: status, body: body, header: http.Header{}, format: fmtAnthropic,
					retryable: retryableStatus(status), unhealthy: status >= 500, msg: data.Error.Message}
			}
			midErr = &upstreamError{provider: "anthropic", status: http.StatusBadGateway, msg: "stream failed: " + data.Error.Message}
		}
		if !cw.committed {
			switch kind {
			case "message_start", "ping", "content_block_start", "":
				held = append(held, ev.raw)
				continue
			}
			cw.commit(http.StatusOK, "text/event-stream; charset=utf-8", ref)
			for _, b := range held {
				if err := cw.write(b); err != nil {
					return result{usage: usage.toLLM()}, err
				}
			}
			held = nil
		}
		if err := cw.write(ev.raw); err != nil {
			return result{usage: usage.toLLM(), completion: text.String()}, err
		}
		cw.flush()
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
