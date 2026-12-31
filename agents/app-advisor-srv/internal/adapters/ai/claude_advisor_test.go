package ai

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/llm"
)

// The gateway uses and bills the tenant sent with each call; the shared
// instance's "default" is platform work.
func TestAdvisorSendsItsTenant(t *testing.T) {
	const tenant = "4b8f3a52-0c9e-4f43-9d0b-1f2a3b4c5d6e"
	for _, c := range []struct{ id, want string }{{tenant, tenant}, {"default", ""}} {
		m := llm.NewScripted(llm.Step{Text: "ok"})
		a := NewClaudeAdvisor(m, c.id)
		if _, err := a.call(context.Background(), llm.TierFast, "sys", []llm.Message{llm.UserText("hi")}, 10, nil); err != nil {
			t.Fatal(err)
		}
		if got := m.Requests[0].Tenant; got != c.want || len(m.Requests[0].Keys) != 0 {
			t.Errorf("TENANT_ID %q: sent tenant %q keys %v", c.id, got, m.Requests[0].Keys)
		}
	}
}
