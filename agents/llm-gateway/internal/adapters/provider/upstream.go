// Package provider calls model providers: raw HTTP for calls passed through in
// the provider's own format, and pkg/llm adapters for calls translated from
// the other format.
package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// Config holds each provider's base URL.
type Config struct {
	// AnthropicBaseURL is the API root without /v1 (default
	// https://api.anthropic.com), as ANTHROPIC_BASE_URL is for the SDK.
	AnthropicBaseURL string
	// OpenAIBaseURL includes /v1 (default https://api.openai.com/v1).
	OpenAIBaseURL string
	// Local maps each local provider ("local", "local-<name>") to its
	// OpenAI-compatible server, including /v1 (vLLM, Ollama, Text Embeddings
	// Inference).
	Local map[string]string
	// Retries is how many times a call is repeated on the same model after a
	// 429, 5xx or overload before the gateway falls back. Default 2.
	Retries int
	// DialTimeout bounds opening a connection to a provider. Default 10s.
	// Without it a connection whose packets are dropped waits for the
	// kernel to give up (about 2 minutes on Linux), and each retry waits
	// again, so a caller on an alias with no fallback model hangs well past
	// its own timeout.
	DialTimeout time.Duration
}

// DefaultDialTimeout is Config.DialTimeout's default.
const DefaultDialTimeout = 10 * time.Second

// Upstream sends calls to providers.
type Upstream struct {
	cfg    Config
	client *http.Client
	sleep  func(context.Context, time.Duration) error

	mu     sync.Mutex
	models map[string]llm.Model
}

// New builds an Upstream. client may be nil.
func New(cfg Config, client *http.Client) *Upstream {
	if cfg.AnthropicBaseURL == "" {
		cfg.AnthropicBaseURL = "https://api.anthropic.com"
	}
	if cfg.OpenAIBaseURL == "" {
		cfg.OpenAIBaseURL = "https://api.openai.com/v1"
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	} else if cfg.Retries == 0 {
		cfg.Retries = 2
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	cfg.AnthropicBaseURL = strings.TrimRight(cfg.AnthropicBaseURL, "/")
	cfg.OpenAIBaseURL = strings.TrimRight(cfg.OpenAIBaseURL, "/")
	local := make(map[string]string, len(cfg.Local))
	for p, base := range cfg.Local {
		local[p] = strings.TrimRight(base, "/")
	}
	cfg.Local = local
	if client == nil {
		// No overall timeout: streams can run for minutes. The caller's
		// context bounds each call; DialTimeout bounds each connect.
		client = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: cfg.DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 5 * time.Minute,
		}}
	}
	return &Upstream{cfg: cfg, client: client, sleep: sleepCtx, models: map[string]llm.Model{}}
}

// URL is the full URL of path on provider.
func (u *Upstream) URL(provider, path string) (string, error) {
	switch provider {
	case "anthropic":
		return u.cfg.AnthropicBaseURL + path, nil
	case "openai":
		return u.cfg.OpenAIBaseURL + path, nil
	}
	if base, err := u.localBase(provider); err != nil || base != "" {
		return base + path, err
	}
	return "", fmt.Errorf("unknown provider %q", provider)
}

// localBase is the base URL of a local provider, "" for any other provider,
// and an error for a local one that is not configured.
func (u *Upstream) localBase(provider string) (string, error) {
	if provider != "local" && !strings.HasPrefix(provider, "local-") {
		return "", nil
	}
	if base := u.cfg.Local[provider]; base != "" {
		return base, nil
	}
	if provider == "local" {
		return "", fmt.Errorf("local models need LLM_LOCAL_BASE_URL")
	}
	return "", fmt.Errorf("%s models need %q in LLM_LOCAL_SERVERS", provider, strings.TrimPrefix(provider, "local-"))
}

// RootURL is the full URL of path at a local server's root, outside its
// OpenAI-compatible /v1 (Text Embeddings Inference serves /rerank there).
func (u *Upstream) RootURL(provider, path string) (string, error) {
	base, err := u.localBase(provider)
	if err != nil {
		return "", err
	}
	if base == "" {
		return "", fmt.Errorf("%s is not a local server", provider)
	}
	return strings.TrimSuffix(base, "/v1") + path, nil
}

// Post sends body to provider's path with key, repeating on 408, 409, 429,
// 5xx and transport errors (Retries times, honouring a short Retry-After).
// The caller closes the response body.
func (u *Upstream) Post(ctx context.Context, provider, path, key string, hdr http.Header, body []byte) (*http.Response, error) {
	url, err := u.URL(provider, path)
	if err != nil {
		return nil, err
	}
	return u.post(ctx, url, provider, key, hdr, body)
}

// PostRoot is Post to path at a local server's root (see RootURL).
func (u *Upstream) PostRoot(ctx context.Context, provider, path, key string, hdr http.Header, body []byte) (*http.Response, error) {
	url, err := u.RootURL(provider, path)
	if err != nil {
		return nil, err
	}
	return u.post(ctx, url, provider, key, hdr, body)
}

func (u *Upstream) post(ctx context.Context, url, provider, key string, hdr http.Header, body []byte) (*http.Response, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			if provider == "anthropic" {
				req.Header.Set("x-api-key", key)
			} else {
				req.Header.Set("Authorization", "Bearer "+key)
			}
		}
		resp, err := u.client.Do(req)
		var wait time.Duration
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			wait = backoff(attempt)
		case Retryable(resp.StatusCode):
			if attempt >= u.cfg.Retries {
				return resp, nil
			}
			wait = retryAfter(resp.Header, attempt)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		default:
			return resp, nil
		}
		if attempt >= u.cfg.Retries {
			return nil, lastErr
		}
		if err := u.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// Retryable reports whether an HTTP status means another try may succeed.
// 529 is Anthropic's "overloaded".
func Retryable(status int) bool {
	return status == 408 || status == 409 || status == 429 || status >= 500
}

func backoff(attempt int) time.Duration {
	return time.Duration(500*(1<<attempt)) * time.Millisecond
}

// retryAfter honours a Retry-After of up to 5 seconds; longer waits are left
// to the fallback model instead.
func retryAfter(h http.Header, attempt int) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s >= 0 {
		if d := time.Duration(s) * time.Second; d <= 5*time.Second {
			return d
		}
	}
	return backoff(attempt)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Model returns the pkg/llm adapter for ref, for calls translated from the
// other API format. The key is passed per call in Request.Keys.
func (u *Upstream) Model(ref string) (llm.Model, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if m := u.models[ref]; m != nil {
		return m, nil
	}
	provider, model := llm.SplitRef(ref)
	var m llm.Model
	switch provider {
	case "anthropic":
		base := u.cfg.AnthropicBaseURL
		if base == "https://api.anthropic.com" {
			base = "" // the public API, where the SDK turns on server-side fallback
		}
		m = llm.NewAnthropic(llm.AnthropicConfig{Model: model, BaseURL: base})
	case "openai":
		m = llm.NewOpenAICompat(llm.OpenAIConfig{Provider: "openai", Model: model, BaseURL: u.cfg.OpenAIBaseURL, MaxTokensField: "max_completion_tokens"})
	default:
		base, err := u.localBase(provider)
		if err != nil {
			return nil, err
		}
		if base == "" {
			return nil, fmt.Errorf("unknown provider %q", provider)
		}
		m = llm.NewOpenAICompat(llm.OpenAIConfig{Provider: provider, Model: model, BaseURL: base})
	}
	u.models[ref] = m
	return m, nil
}
