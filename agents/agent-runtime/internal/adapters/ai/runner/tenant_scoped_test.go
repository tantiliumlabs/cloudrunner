package runner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// scopedTool stands for an external MCP tool whose server filters by the
// tenant header.
type scopedTool struct {
	llm.Tool
	scoped bool
}

func (s scopedTool) TenantScoped() bool { return s.scoped }

func TestTenantRunsKeepServerScopedTools(t *testing.T) {
	mk := func(name string) llm.Tool {
		return llm.NewRawTool(name, "", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) { return "", nil })
	}
	all := []llm.Tool{
		mk("get_app_memory_trend"), // tenant-safe by namespace injection
		mk("get_cluster_cost"),     // host-wide
		scopedTool{Tool: mk("knowledge__search_docs"), scoped: true},
		scopedTool{Tool: mk("other__lookup"), scoped: false},
	}
	var got []string
	for _, tool := range filterTenantSafeTools(all) {
		got = append(got, tool.Spec().Name)
	}
	if len(got) != 2 || got[0] != "get_app_memory_trend" || got[1] != "knowledge__search_docs" {
		t.Fatalf("tenant tools %v", got)
	}
}
