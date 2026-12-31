package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

type chatHead struct {
	Model               string `json:"model"`
	Stream              bool   `json:"stream"`
	MaxTokens           int64  `json:"max_tokens"`
	MaxCompletionTokens int64  `json:"max_completion_tokens"`
	StreamOptions       *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// chatCompletions serves POST /v1/chat/completions, the OpenAI format. OpenAI
// and local OpenAI-compatible models get the request as sent; Claude models
// get it translated.
func (h *handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r, fmtOpenAI)
	if !ok {
		return
	}
	var head chatHead
	if err := json.Unmarshal(body, &head); err != nil {
		badRequest(w, fmtOpenAI, "request body is not valid JSON: "+err.Error())
		return
	}
	includeUsage := head.StreamOptions != nil && head.StreamOptions.IncludeUsage
	call := callFrom(r, domain.OpChat, head.Model)
	maxTokens := head.MaxCompletionTokens
	if maxTokens == 0 {
		maxTokens = head.MaxTokens
	}
	h.serve(w, r, fmtOpenAI, call, body, estimateTokens(body, maxTokens), func(ctx context.Context, ref, key string, cw *commitWriter) (result, error) {
		provider, model := llm.SplitRef(ref)
		if provider != "anthropic" {
			return h.openAIPassthrough(ctx, provider, ref, model, key, body, head.Stream, includeUsage, cw)
		}
		req, err := openAIToLLM(body)
		if err != nil {
			return result{}, err
		}
		req.Keys = map[string]string{provider: key}
		req.Tenant = call.Tenant
		return h.translated(ctx, ref, req, head.Stream, cw, newOpenAIRenderer(includeUsage))
	})
}

type openAIUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// toLLM splits OpenAI's prompt count, which includes cached tokens.
func (u openAIUsage) toLLM() llm.Usage {
	cached := min(u.PromptTokensDetails.CachedTokens, u.PromptTokens)
	return llm.Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached, OutputTokens: u.CompletionTokens}
}

func (h *handler) openAIPassthrough(ctx context.Context, provider, ref, model, key string, body []byte, stream, includeUsage bool, cw *commitWriter) (result, error) {
	var extra map[string]any
	if stream {
		// Always ask for the usage chunk so the call can be metered; it is
		// passed on only if the caller asked for it.
		extra = map[string]any{"stream_options": map[string]any{"include_usage": true}}
	}
	out, err := setModel(body, model, extra)
	if err != nil {
		return result{}, err
	}
	resp, err := h.d.Upstream.Post(ctx, provider, "/chat/completions", key, nil, out)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return result{}, newUpstreamError(provider, fmtOpenAI, resp)
	}
	if !stream || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return result{}, err
		}
		var v struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage openAIUsage `json:"usage"`
		}
		_ = json.Unmarshal(raw, &v)
		text := ""
		if len(v.Choices) > 0 {
			text = v.Choices[0].Message.Content
		}
		cw.commit(http.StatusOK, "application/json", ref)
		return result{usage: v.Usage.toLLM(), completion: text}, cw.write(raw)
	}
	return relayOpenAIStream(resp.Body, provider, ref, includeUsage, cw)
}

// relayOpenAIStream copies an OpenAI chunk stream, holding chunks back until
// one carries output, and reads the usage chunk.
func relayOpenAIStream(body io.Reader, provider, ref string, includeUsage bool, cw *commitWriter) (result, error) {
	br := bufio.NewReaderSize(body, 64<<10)
	var usage llm.Usage
	var text strings.Builder
	var held [][]byte
	var midErr error
	for {
		ev, err := readEvent(br)
		if err == io.EOF {
			if !cw.committed {
				return result{usage: usage}, &upstreamError{provider: provider, status: http.StatusBadGateway, retryable: true, unhealthy: true, msg: "stream ended before any output"}
			}
			return result{usage: usage, completion: text.String()}, midErr
		}
		if err != nil {
			return result{usage: usage, completion: text.String()}, err
		}
		done := bytes.Equal(bytes.TrimSpace(ev.data), []byte("[DONE]"))
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string          `json:"content"`
					ToolCalls json.RawMessage `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *openAIUsage `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if !done {
			_ = json.Unmarshal(ev.data, &chunk)
		}
		if chunk.Error != nil {
			if !cw.committed {
				return result{usage: usage}, &upstreamError{provider: provider, status: http.StatusBadGateway, retryable: true, unhealthy: true, msg: chunk.Error.Message}
			}
			midErr = &upstreamError{provider: provider, status: http.StatusBadGateway, msg: "stream failed: " + chunk.Error.Message}
		}
		usageOnly := chunk.Usage != nil && len(chunk.Choices) == 0
		if chunk.Usage != nil {
			usage = chunk.Usage.toLLM()
		}
		output := done || chunk.Error != nil
		for _, c := range chunk.Choices {
			text.WriteString(c.Delta.Content)
			if c.Delta.Content != "" || len(c.Delta.ToolCalls) > 0 || c.FinishReason != nil {
				output = true
			}
		}
		if usageOnly && !includeUsage {
			continue
		}
		if !cw.committed {
			if !output {
				held = append(held, ev.raw)
				continue
			}
			cw.commit(http.StatusOK, "text/event-stream; charset=utf-8", ref)
			for _, b := range held {
				if err := cw.write(b); err != nil {
					return result{usage: usage}, err
				}
			}
			held = nil
		}
		if err := cw.write(ev.raw); err != nil {
			return result{usage: usage, completion: text.String()}, err
		}
		cw.flush()
	}
}

type embeddingsHead struct {
	Model string `json:"model"`
}

// embeddings serves POST /v1/embeddings (OpenAI format) from the embed alias:
// Text Embeddings Inference in the cluster, or a hosted OpenAI model.
func (h *handler) embeddings(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r, fmtOpenAI)
	if !ok {
		return
	}
	var head embeddingsHead
	if err := json.Unmarshal(body, &head); err != nil {
		badRequest(w, fmtOpenAI, "request body is not valid JSON: "+err.Error())
		return
	}
	call := callFrom(r, domain.OpEmbeddings, head.Model)
	h.serve(w, r, fmtOpenAI, call, body, int64(len(body))/4, func(ctx context.Context, ref, key string, cw *commitWriter) (result, error) {
		provider, model := llm.SplitRef(ref)
		out, err := setModel(body, model, nil)
		if err != nil {
			return result{}, err
		}
		resp, err := h.d.Upstream.Post(ctx, provider, "/embeddings", key, nil, out)
		if err != nil {
			return result{}, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return result{}, newUpstreamError(provider, fmtOpenAI, resp)
		}
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return result{}, err
		}
		var v struct {
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
				TotalTokens  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		_ = json.Unmarshal(raw, &v)
		cw.commit(http.StatusOK, "application/json", ref)
		return result{usage: llm.Usage{InputTokens: max(v.Usage.PromptTokens, v.Usage.TotalTokens)}}, cw.write(raw)
	})
}

// models serves GET /v1/models: the aliases and the models behind each.
func (h *handler) models(w http.ResponseWriter, _ *http.Request) {
	type model struct {
		ID      string   `json:"id"`
		Object  string   `json:"object"`
		OwnedBy string   `json:"owned_by"`
		Models  []string `json:"models"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list"}
	for _, a := range h.d.Gateway.Routes.List() {
		out.Data = append(out.Data, model{ID: a.Name, Object: "model", OwnedBy: "llm-gateway", Models: a.Models})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
