//go:build evals

package evals

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// TestLiveMatrix runs every scenario on each model in EVAL_MODELS (comma-
// separated refs, e.g. "anthropic/claude-sonnet-5-5,openai/gpt-5,local/qwen3-32b")
// through llm-gateway: LLM_GATEWAY_URL and LLM_GATEWAY_TOKEN_FILE (a token
// for a caller the gateway allows), and each model in one of the gateway's
// aliases or LLM_ALLOWED_MODELS. Calls are metered as kind "eval". It
// writes the matrix to EVAL_REPORT (default eval-matrix.md) and the raw
// results next to it as JSON. It calls real models and costs money:
//
//	EVAL_MODELS=anthropic/claude-haiku-5-5 LLM_GATEWAY_URL=http://localhost:8119 \
//	  go test -tags=evals -run TestLiveMatrix -v ./internal/evals/
func TestLiveMatrix(t *testing.T) {
	refs := strings.Split(os.Getenv("EVAL_MODELS"), ",")
	if strings.TrimSpace(refs[0]) == "" {
		t.Skip("EVAL_MODELS not set")
	}
	gw := llm.GatewayFromEnv(os.Getenv)
	if gw == nil {
		t.Fatal("LLM_GATEWAY_URL not set")
	}
	router := llm.NewGatewayRouter(gw.WithLabels(func(context.Context) llm.CallLabels {
		return llm.CallLabels{Agent: "evals", Kind: "eval"}
	}))
	scs, err := LoadScenarios()
	if err != nil {
		t.Fatal(err)
	}
	var results []Result
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		m := pinnedRef{router: router, ref: ref}
		for _, sc := range scs {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			res := Run(ctx, m, sc)
			cancel()
			results = append(results, res)
			t.Logf("%-28s %-36s pass=%v tokens=%d %v", sc.Name, ref, res.Pass, res.Tokens, res.Failures)
		}
	}
	report := os.Getenv("EVAL_REPORT")
	if report == "" {
		report = "eval-matrix.md"
	}
	matrix := Matrix(results)
	if err := os.WriteFile(report, []byte("# Agent model compatibility matrix\n\nGenerated "+time.Now().UTC().Format(time.RFC3339)+"\n\n"+matrix), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(results, "", "  ")
	_ = os.WriteFile(strings.TrimSuffix(report, ".md")+".json", raw, 0o644)
	t.Log("\n" + matrix)
}

// pinnedRef sends every request to one model reference through the router.
type pinnedRef struct {
	router *llm.Router
	ref    string
}

func (p pinnedRef) Name() string                   { return p.ref }
func (p pinnedRef) Capabilities() llm.Capabilities { return llm.Capabilities{Tools: true} }
func (p pinnedRef) Generate(ctx context.Context, req *llm.Request, on func(llm.Event)) (*llm.Response, error) {
	r := *req
	r.Model = p.ref
	return p.router.Generate(ctx, &r, on)
}
