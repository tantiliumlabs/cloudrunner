package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// ErrBudgetExceeded is returned by RemoteUsage.Budget when agent-runtime says
// the caller's monthly AI spend cap is used up. The call is not made.
var ErrBudgetExceeded = errors.New("llm: monthly AI spending limit reached")

// RemoteUsage meters a service's model calls in agent-runtime, so every call
// on the platform lands in one usage table and counts against the same
// monthly budget caps. Plug it into a Router as Budget and Meter.
//
// Settings (all three are needed; with any missing, RemoteUsageFromEnv
// returns nil and nothing changes):
//
//	AI_USAGE_URL      agent-runtime's base URL, e.g. http://agent-runtime:8111
//	AI_USAGE_API_KEY  the internal key agent-runtime accepts on /internal/v1
//	AI_USAGE_SOURCE   this service's name, shown in AI Usage (e.g. rca-engine)
type RemoteUsage struct {
	URL    string
	Key    string
	Source string
	HTTP   *http.Client
	// async runs Meter's report; tests replace it to wait for the report.
	async func(func())
}

// RemoteUsageFromEnv builds a RemoteUsage from the settings above, or nil.
func RemoteUsageFromEnv(getenv func(string) string) *RemoteUsage {
	url := strings.TrimRight(strings.TrimSpace(getenv("AI_USAGE_URL")), "/")
	key := strings.TrimSpace(getenv("AI_USAGE_API_KEY"))
	source := strings.TrimSpace(getenv("AI_USAGE_SOURCE"))
	if url == "" || key == "" || source == "" {
		return nil
	}
	return &RemoteUsage{URL: url, Key: key, Source: source, HTTP: &http.Client{Timeout: 5 * time.Second}}
}

// Attach makes r check the budget before every call and report every call's
// usage. A nil RemoteUsage leaves r unchanged.
func (u *RemoteUsage) Attach(r *Router) {
	if u == nil || r == nil {
		return
	}
	r.Budget = u.Budget
	r.Meter = u.Meter
}

type usageReport struct {
	Source           string `json:"source"`
	TenantID         string `json:"tenant_id,omitempty"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
}

// Meter reports one call in the background; it never delays or fails the
// call. Failures are logged.
func (u *RemoteUsage) Meter(ctx context.Context, req *Request, model string, usage Usage) {
	if usage == (Usage{}) {
		return
	}
	body := usageReport{
		Source: u.Source, TenantID: req.Tenant, Model: model,
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens,
	}
	run := u.async
	if run == nil {
		run = func(f func()) { go f() }
	}
	run(func() {
		// The call already happened: report it even if the caller is gone.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := u.post(rctx, "/internal/v1/usage", body); err != nil {
			slog.Warn("report model usage to agent-runtime", "source", u.Source, "model", model, "err", err)
		}
	})
}

// Budget asks agent-runtime whether the call's tenant (or the platform, for
// a call with no tenant) is under its monthly cap. It fails open: if
// agent-runtime can't answer, the call goes ahead and is still metered.
func (u *RemoteUsage) Budget(ctx context.Context, req *Request) error {
	status, err := u.post(ctx, "/internal/v1/budget/check", map[string]string{"tenant_id": req.Tenant})
	if status == http.StatusPaymentRequired {
		return ErrBudgetExceeded
	}
	if err != nil {
		slog.Warn("AI budget check unavailable; allowing the call", "source", u.Source, "err", err)
	}
	return nil
}

func (u *RemoteUsage) post(ctx context.Context, path string, body any) (int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", u.Key)
	client := u.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s: status %d", path, resp.StatusCode)
	}
	return resp.StatusCode, nil
}
