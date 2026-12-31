package agentdefs

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEmbeddedDefinitionsLoad(t *testing.T) {
	defs, err := All()
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 10 {
		t.Errorf("got %d agents, want 10", len(defs))
	}
	for _, d := range defs {
		if d.Digest == "" || !strings.HasPrefix(d.SPIFFEID(), "spiffe://tcr/agent/") {
			t.Errorf("%s: digest or identity missing", d.ID)
		}
	}
}

const good = `id: a-b
version: 1.0.0
name: A
purpose: p
owner: o
kind: llm-agent
status: draft
runtime: agent-core
interface: run
scope: [tenant]
autonomy: observe
model: {tier: fast}
limits: {max_iterations: 3}
tools:
  - {name: get_x, access: read}
delegates_to: []
evals: {min_score: 0.8}
`

func fsWith(yaml string, extra map[string]string) fstest.MapFS {
	m := fstest.MapFS{"a-b/agent.yaml": {Data: []byte(yaml)}, "a-b/prompt.md": {Data: []byte("hi\n")}, "a-b/evals/x.json": {Data: []byte("{}")}}
	for k, v := range extra {
		if v == "" {
			delete(m, k)
		} else {
			m[k] = &fstest.MapFile{Data: []byte(v)}
		}
	}
	return m
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"good":               fsWith(good, nil),
		"unknown field":      fsWith(good+"extra: 1\n", nil),
		"id not folder":      fsWith(strings.Replace(good, "id: a-b", "id: a-c", 1), nil),
		"bad version":        fsWith(strings.Replace(good, "1.0.0", "1.0", 1), nil),
		"no tools":           fsWith(strings.Replace(good, "  - {name: get_x, access: read}\n", "", 1), nil),
		"observe changes":    fsWith(strings.Replace(good, "access: read", "access: change", 1), nil),
		"no prompt":          fsWith(good, map[string]string{"a-b/prompt.md": ""}),
		"no evals":           fsWith(good, map[string]string{"a-b/evals/x.json": ""}),
		"bad delegate":       fsWith(strings.Replace(good, "delegates_to: []", "delegates_to: [nobody]", 1), nil),
		"bad tenant tools":   fsWith(good+"tenant_tools: [get_y]\n", nil),
		"active, 1 scenario": fsWith(strings.Replace(good, "status: draft", "status: active", 1), nil),
		"good limits":        fsWith(strings.Replace(good, "{max_iterations: 3}", "{max_iterations: 3, max_tokens: 100000, max_cost_usd: 0.5, max_duration: 10m}", 1), nil),
		"bad duration":       fsWith(strings.Replace(good, "{max_iterations: 3}", "{max_iterations: 3, max_duration: soon}", 1), nil),
		"short duration":     fsWith(strings.Replace(good, "{max_iterations: 3}", "{max_iterations: 3, max_duration: 5s}", 1), nil),
		"negative cost":      fsWith(strings.Replace(good, "{max_iterations: 3}", "{max_iterations: 3, max_cost_usd: -1}", 1), nil),
	}
	for name, fsys := range cases {
		_, err := load(fsys)
		if (err == nil) != strings.HasPrefix(name, "good") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestActiveWithTenScenarios(t *testing.T) {
	extra := map[string]string{}
	for i := range MinActiveScenarios {
		extra[fmt.Sprintf("a-b/evals/s%d.json", i)] = "{}"
	}
	if _, err := load(fsWith(strings.Replace(good, "status: draft", "status: active", 1), extra)); err != nil {
		t.Fatalf("active agent with %d scenarios: %v", MinActiveScenarios, err)
	}
}

func TestPromptKeepsItsText(t *testing.T) {
	defs, err := load(fsWith(good, nil))
	if err != nil {
		t.Fatal(err)
	}
	if defs[0].Prompt != "hi" {
		t.Errorf("prompt = %q", defs[0].Prompt)
	}
}
