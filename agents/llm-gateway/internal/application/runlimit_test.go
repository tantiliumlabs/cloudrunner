package application

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

func TestRunLimits(t *testing.T) {
	ctx := context.Background()
	usage := &memUsage{rows: []*domain.Usage{
		{RunID: "r1", InputTokens: 9000, OutputTokens: 1000, CostUSD: 0.40},
		{RunID: "other", InputTokens: 1e6, CostUSD: 50},
	}}
	routes, err := RoutesFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Routes: routes, Usage: usage}
	call := func(usd float64, tokens int64, tenant string) error {
		_, _, err := g.Plan(ctx, domain.Call{Run: "r1", Tenant: tenant, Op: domain.OpChat, Model: "standard", RunMaxUSD: usd, RunMaxTokens: tokens})
		return err
	}
	if err := call(0.50, 20000, "t1"); err != nil {
		t.Fatalf("under both limits: %v", err)
	}
	if err := call(0, 0, "t1"); err != nil {
		t.Fatalf("no limits: %v", err)
	}
	for name, err := range map[string]error{"spend": call(0.40, 0, "t1"), "tokens": call(0, 10000, "")} {
		var ue *domain.UserError
		if !errors.As(err, &ue) || ue.Status != http.StatusPaymentRequired || ue.Type != "run_limit_exceeded" || !errors.Is(err, domain.ErrRunLimit) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Unreadable usage: a tenant's call waits, a platform call goes ahead.
	usage.err = errors.New("db down")
	var ue *domain.UserError
	if err := call(0.5, 0, "t1"); !errors.As(err, &ue) || ue.Status != http.StatusServiceUnavailable {
		t.Fatalf("tenant, usage unreadable: %v", err)
	}
	if err := call(0.5, 0, ""); err != nil {
		t.Fatalf("platform, usage unreadable: %v", err)
	}
}
