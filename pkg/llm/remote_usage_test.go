package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRemoteUsageFromEnvNeedsAllSettings(t *testing.T) {
	env := map[string]string{"AI_USAGE_URL": "http://agent-runtime:8111/", "AI_USAGE_API_KEY": "k"}
	if RemoteUsageFromEnv(func(k string) string { return env[k] }) != nil {
		t.Fatal("want nil without AI_USAGE_SOURCE")
	}
	env["AI_USAGE_SOURCE"] = "rca-engine"
	u := RemoteUsageFromEnv(func(k string) string { return env[k] })
	if u == nil || u.URL != "http://agent-runtime:8111" || u.Source != "rca-engine" {
		t.Fatalf("got %+v", u)
	}
	var nilUsage *RemoteUsage
	r := &Router{}
	nilUsage.Attach(r) // must not panic or set hooks
	if r.Budget != nil || r.Meter != nil {
		t.Fatal("nil RemoteUsage must leave the router unchanged")
	}
}

func TestRemoteUsageReportsAndChecksBudget(t *testing.T) {
	var got usageReport
	var budgetTenant string
	overBudget := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/internal/v1/usage":
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(http.StatusNoContent)
		case "/internal/v1/budget/check":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			budgetTenant = b["tenant_id"]
			if overBudget {
				w.WriteHeader(http.StatusPaymentRequired)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u := &RemoteUsage{URL: srv.URL, Key: "secret", Source: "kubeopera-ai", async: func(f func()) { f() }}
	req := &Request{Tenant: "t1"}

	u.Meter(context.Background(), req, "anthropic/claude-sonnet-5-5", Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5})
	if got.Source != "kubeopera-ai" || got.TenantID != "t1" || got.Model != "anthropic/claude-sonnet-5-5" || got.InputTokens != 100 || got.OutputTokens != 20 || got.CacheReadTokens != 5 {
		t.Fatalf("report: got %+v", got)
	}

	if err := u.Budget(context.Background(), req); err != nil || budgetTenant != "t1" {
		t.Fatalf("under budget: err %v, tenant %q", err, budgetTenant)
	}
	overBudget = true
	if err := u.Budget(context.Background(), req); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("over budget: want ErrBudgetExceeded, got %v", err)
	}
}

func TestRemoteUsageBudgetFailsOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	srv.Close() // unreachable
	u := &RemoteUsage{URL: srv.URL, Key: "k", Source: "s"}
	if err := u.Budget(context.Background(), &Request{}); err != nil {
		t.Fatalf("agent-runtime down must not block calls, got %v", err)
	}
}

func TestRouterRefusesCallOverBudget(t *testing.T) {
	m := NewScripted()
	m.Ref = "anthropic/claude-sonnet-5-5"
	r := NewRouter([]Model{m}, nil)
	r.Budget = func(context.Context, *Request) error { return ErrBudgetExceeded }
	if _, err := r.Generate(context.Background(), &Request{Messages: []Message{UserText("hi")}}, nil); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("want ErrBudgetExceeded, got %v", err)
	}
}
