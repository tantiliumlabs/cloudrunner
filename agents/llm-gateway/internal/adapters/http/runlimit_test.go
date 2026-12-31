package http

import (
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

func TestRunLimitHeaders(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/messages", nil)
	r.Header.Set("X-Run-ID", "r1")
	r.Header.Set("X-Run-Max-Cost-USD", "0.75")
	r.Header.Set("X-Run-Max-Tokens", "300000")
	c := callFrom(r, domain.OpChat, "standard")
	if c.RunMaxUSD != 0.75 || c.RunMaxTokens != 300000 {
		t.Fatalf("limits %+v", c)
	}
	for _, bad := range []string{"-1", "NaN", "lots", "+Inf"} {
		r.Header.Set("X-Run-Max-Cost-USD", bad)
		if c := callFrom(r, domain.OpChat, "standard"); c.RunMaxUSD != 0 {
			t.Fatalf("%q read as %v", bad, c.RunMaxUSD)
		}
	}
	r.Header.Del("X-Run-ID")
	r.Header.Set("X-Run-Max-Cost-USD", "1")
	if c := callFrom(r, domain.OpChat, "standard"); c.RunMaxUSD != 0 {
		t.Fatal("limit applied outside a run")
	}
}
