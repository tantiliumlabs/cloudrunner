package registry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
)

func TestPublishSendsEveryEntry(t *testing.T) {
	var mu sync.Mutex
	got := map[string]json.RawMessage{}
	conflict := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer sa-token" {
			t.Errorf("%s %s auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got[r.URL.Path] = body
		mu.Unlock()
		if r.URL.Path == conflict {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"taken"}`))
		}
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	all, err := tools.BuildAllTools(&tools.ServiceURLs{})
	if err != nil {
		t.Fatal(err)
	}
	cat := Catalogue{Server: ToolCatalogue("http://agent-runtime:8111/mcp", all), Models: []Model{{Ref: "anthropic/m", Tiers: []string{"standard"}}}}
	for _, d := range agentdefs.MustAll() {
		cat.Agents = append(cat.Agents, Agent{Definition: d, Eval: EvalSummary{Mode: "scripted", Scenarios: 1, Passed: 1}})
	}
	p := New(srv.URL, tokenFile)
	if err := p.Publish(context.Background(), cat); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(cat.Agents)+2 {
		t.Fatalf("sent %d requests", len(got))
	}
	var sre struct {
		Definition struct {
			ID, Digest string
			Tools      []struct{ Name, Access string }
		}
		Eval EvalSummary
	}
	_ = json.Unmarshal(got["/internal/v1/agents/sre-orchestrator/versions/1.0.0"], &sre)
	if sre.Definition.ID != "sre-orchestrator" || !strings.HasPrefix(sre.Definition.Digest, "sha256:") || len(sre.Definition.Tools) == 0 || sre.Eval.Passed != 1 {
		t.Fatalf("sre body: %s", got["/internal/v1/agents/sre-orchestrator/versions/1.0.0"])
	}
	if strings.Contains(string(got["/internal/v1/agents/sre-orchestrator/versions/1.0.0"]), "You are") {
		t.Fatal("the prompt is not published; its digest pins it")
	}
	var server MCPServer
	_ = json.Unmarshal(got["/internal/v1/mcp-servers/platform-tools"], &server)
	changes := 0
	for _, tl := range server.Tools {
		if tl.Effect == "change" {
			changes++
			if !tl.AgentOnly {
				t.Errorf("%s changes things but is not agent-only", tl.Name)
			}
		}
	}
	if changes != len(tools.WriteTools) {
		t.Errorf("%d change tools, want %d", changes, len(tools.WriteTools))
	}

	conflict = "/internal/v1/agents/sre-orchestrator/versions/1.0.0"
	if err := p.Publish(context.Background(), cat); !errors.Is(err, ErrVersionTaken) {
		t.Fatalf("conflict: %v", err)
	}
}
