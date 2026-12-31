package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func TestGatewayLabelsAndUserErrors(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"budget_exceeded","message":"Monthly AI spending limit reached ($5.00 of $5.00)."}}`)
	}))
	defer srv.Close()
	r := llm.NewGatewayRouter(userFacing{llm.NewGateway(llm.GatewayConfig{URL: srv.URL, Token: "t"}).WithLabels(gatewayLabels)})
	ctx := usage.With(context.Background(), usage.Attribution{Kind: domain.UsageRun, TenantID: "t1", RunID: "r1", AgentType: "observability"})
	_, err := r.Generate(ctx, &llm.Request{Tier: llm.TierStandard}, nil)
	var ue *domain.UserError
	if !errors.As(err, &ue) || ue.Msg != "Monthly AI spending limit reached ($5.00 of $5.00)." {
		t.Fatalf("err %v", err)
	}
	if services.Retryable(ctx, err) {
		t.Fatal("a spent cap is not retried")
	}
	if got.Get("X-Tenant-ID") != "t1" || got.Get("X-Run-ID") != "r1" || got.Get("X-Agent-ID") != "observability" || got.Get("X-Usage-Kind") != "run" {
		t.Fatalf("headers %v", got)
	}
}

func TestModelEntriesFromGatewayAliases(t *testing.T) {
	prices := usage.Prices{"anthropic/claude-sonnet-5-5": {Input: 3, Output: 15}}
	got := modelEntries([]llm.Alias{
		{Name: "fast", Models: []string{"anthropic/claude-haiku-5-5"}},
		{Name: "standard", Models: []string{"anthropic/claude-sonnet-5-5", "local/qwen"}},
		{Name: "deep", Models: []string{"anthropic/claude-sonnet-5-5"}},
		{Name: "embed", Models: []string{"local/bge-m3"}},
	}, prices)
	if len(got) != 3 || got[1].Ref != "anthropic/claude-sonnet-5-5" || got[1].InputPrice != 3 ||
		len(got[1].Tiers) != 2 || got[1].Tiers[1] != "deep" || got[2].Ref != "local/qwen" {
		t.Fatalf("%+v", got)
	}
	if modelEntries(nil, prices) != nil {
		t.Fatal("no aliases: no models")
	}
}
