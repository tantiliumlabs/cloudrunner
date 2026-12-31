package runner

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// The shape knowledge-service's mcp.FormatSearch writes.
const searchResult = `2 passages for "node group schedule". (Partial search: vector skipped.)

[1] Node groups › Schedules
source: docs · updated 2026-12-20 · document_id: doc-1
url: https://docs.example.com/nodes/node-groups#schedules
Scale a node group on a schedule. See [2] below for limits.

[2] Night mode
source: runbook · updated 2026-12-13 · document_id: doc-2
url: javascript:alert(1)
[3] not a header: no metadata line follows
Workloads stop at 16:00.`

func TestParseSearchSources(t *testing.T) {
	got := parseSearchSources(searchResult)
	want := []ChatSource{
		{N: 1, Title: "Node groups", Heading: "Schedules", Source: "docs", Updated: "2026-12-20", DocumentID: "doc-1", URL: "https://docs.example.com/nodes/node-groups#schedules"},
		{N: 2, Title: "Night mode", Source: "runbook", Updated: "2026-12-13", DocumentID: "doc-2"}, // non-web URL dropped
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sources:\n got %+v\nwant %+v", got, want)
	}
	if s := parseSearchSources(`No passages found for "x".`); s != nil {
		t.Fatalf("no passages: got %+v", s)
	}
}

func TestChatToolEmitsSourcesAfterADocumentSearch(t *testing.T) {
	search := llm.WithEffect(llm.NewRawTool("knowledge__search_docs", "search", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return searchResult, nil
	}), llm.EffectReadOnly)
	var log eventLog
	out := chatTool{Tool: search, emit: log.emit}.Call(context.Background(), json.RawMessage(`{}`))
	if out.Content != searchResult {
		t.Fatalf("the model must get the result unchanged")
	}
	if got := log.types(); !slices.Equal(got, []string{"tool_start", "tool_end", "sources"}) {
		t.Fatalf("events = %v", got)
	}
	if e := log.events[2]; len(e.Sources) != 2 || e.Tool != "knowledge__search_docs" {
		t.Fatalf("sources event = %+v", e)
	}

	// Another tool's output is never read for sources, even in the same shape.
	var other eventLog
	plain := llm.WithEffect(llm.NewRawTool("get_cluster_cost", "cost", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return searchResult, nil
	}), llm.EffectReadOnly)
	chatTool{Tool: plain, emit: other.emit}.Call(context.Background(), json.RawMessage(`{}`))
	if got := other.types(); !slices.Equal(got, []string{"tool_start", "tool_end"}) {
		t.Fatalf("events = %v", got)
	}
}

func TestChatToolMarksAFailedTool(t *testing.T) {
	failing := llm.WithEffect(llm.NewRawTool("knowledge__search_docs", "search", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return "", context.DeadlineExceeded
	}), llm.EffectReadOnly)
	var log eventLog
	chatTool{Tool: failing, emit: log.emit}.Call(context.Background(), json.RawMessage(`{}`))
	if got := log.types(); !slices.Equal(got, []string{"tool_start", "tool_end"}) || !log.events[1].Failed {
		t.Fatalf("events = %+v", log.events)
	}
}
