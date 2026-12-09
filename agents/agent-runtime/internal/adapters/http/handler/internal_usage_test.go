package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

type recordedCall struct {
	attr  usage.Attribution
	model string
	u     llm.Usage
}

type fakeRecorder struct{ calls []recordedCall }

func (f *fakeRecorder) Record(ctx context.Context, req *llm.Request, model string, u llm.Usage) {
	a := usage.From(ctx)
	f.calls = append(f.calls, recordedCall{attr: *a, model: model, u: u})
}

type fakeBudget struct{ over map[string]bool }

func (f fakeBudget) Check(_ context.Context, req *llm.Request) error {
	if f.over[req.Tenant] {
		return fmt.Errorf("%w (spent $10.00 of $10.00)", domain.ErrBudgetExceeded)
	}
	return nil
}

func internalRouter(rec *fakeRecorder, b fakeBudget) http.Handler {
	h := &Handler{}
	h.SetInternalUsage("secret", rec, b)
	r := chi.NewRouter()
	h.registerInternalUsage(r)
	return r
}

func post(t *testing.T, srv http.Handler, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("X-Internal-Key", key)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestInternalUsageNeedsTheKey(t *testing.T) {
	srv := internalRouter(&fakeRecorder{}, fakeBudget{})
	for _, key := range []string{"", "wrong"} {
		if got := post(t, srv, "/internal/v1/usage", key, `{}`).Code; got != http.StatusUnauthorized {
			t.Errorf("key %q: want 401, got %d", key, got)
		}
	}
}

func TestInternalUsageOffWithoutKey(t *testing.T) {
	h := &Handler{}
	h.SetInternalUsage("  ", &fakeRecorder{}, fakeBudget{})
	r := chi.NewRouter()
	h.registerInternalUsage(r)
	if got := post(t, r, "/internal/v1/usage", "x", `{}`).Code; got != http.StatusNotFound {
		t.Fatalf("want routes absent (404), got %d", got)
	}
}

func TestInternalUsageRecordsServiceCall(t *testing.T) {
	rec := &fakeRecorder{}
	srv := internalRouter(rec, fakeBudget{})

	res := post(t, srv, "/internal/v1/usage", "secret",
		`{"source":"support-chat","tenant_id":"t1","model":"claude-sonnet-5-5","input_tokens":120,"output_tokens":30,"cache_read_tokens":7,"host_key":true}`)
	if res.Code != http.StatusNoContent {
		t.Fatalf("want 204, got %d %s", res.Code, res.Body.String())
	}
	if len(rec.calls) != 1 {
		t.Fatalf("want 1 recorded call, got %d", len(rec.calls))
	}
	c := rec.calls[0]
	if c.model != "anthropic/claude-sonnet-5-5" {
		t.Errorf("bare model should get its provider, got %q", c.model)
	}
	if c.attr.Kind != domain.UsageService || c.attr.TenantID != "t1" || c.attr.AgentType != "support-chat" || !c.attr.HostKey {
		t.Errorf("attribution: got %+v", c.attr)
	}
	if c.u.InputTokens != 120 || c.u.OutputTokens != 30 || c.u.CacheReadTokens != 7 {
		t.Errorf("usage: got %+v", c.u)
	}
}

func TestInternalUsageRejectsBadReports(t *testing.T) {
	srv := internalRouter(&fakeRecorder{}, fakeBudget{})
	for _, body := range []string{
		`not json`,
		`{"model":"anthropic/x"}`,
		`{"source":"s"}`,
		`{"source":"s","model":"anthropic/x","input_tokens":-1}`,
	} {
		if got := post(t, srv, "/internal/v1/usage", "secret", body).Code; got != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", body, got)
		}
	}
}

func TestInternalBudgetCheck(t *testing.T) {
	srv := internalRouter(&fakeRecorder{}, fakeBudget{over: map[string]bool{"broke": true}})

	if got := post(t, srv, "/internal/v1/budget/check", "secret", `{"tenant_id":"t1"}`); got.Code != http.StatusOK {
		t.Fatalf("under cap: want 200, got %d", got.Code)
	}
	res := post(t, srv, "/internal/v1/budget/check", "secret", `{"tenant_id":"broke"}`)
	if res.Code != http.StatusPaymentRequired || !strings.Contains(res.Body.String(), "monthly AI spending limit") {
		t.Fatalf("over cap: want 402 with the user message, got %d %s", res.Code, res.Body.String())
	}
}
