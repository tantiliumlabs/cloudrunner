package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// When a turn's context passes 70% of the window, older tool outputs are
// cleared; the last two turns of results and every call/result pair stay.
func TestRunLoopCompactsOldToolResults(t *testing.T) {
	big := strings.Repeat("x", 500)
	tool := NewRawTool("t", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) { return big, nil })
	step := func(id string, in int64) Step {
		return Step{Calls: []ToolCall{Call(id, "t", nil)}, Usage: Usage{InputTokens: in}}
	}
	m := NewScripted(step("1", 100), step("2", 200), step("3", 300), step("4", 800), Step{Text: "done"})
	var compacted []int
	res, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{tool}, LoopConfig{
		ContextWindow: 1000,
		OnCompact:     func(n int, _ int64) { compacted = append(compacted, n) },
	}, nil)
	if err != nil || res.Text() != "done" {
		t.Fatalf("err %v res %+v", err, res)
	}
	// Turn 4 used 800 of 1000. Results of calls 1-3 are in by then; the
	// last two turns (2 and 3) are kept, so call 1's result is cleared.
	if res.Compactions != 1 || len(compacted) != 1 || compacted[0] != 1 {
		t.Fatalf("compactions %d %v", res.Compactions, compacted)
	}
	last := m.Requests[4].Messages
	var cleared, kept int
	for _, msg := range last {
		for _, p := range msg.Parts {
			if p.ToolResult == nil {
				continue
			}
			if strings.HasPrefix(p.ToolResult.Content, clearedPrefix) {
				cleared++
			} else if strings.Contains(p.ToolResult.Content, big) {
				kept++
			}
		}
	}
	if cleared != 1 || kept != 3 {
		t.Fatalf("cleared %d kept %d", cleared, kept)
	}
	// Every call still has its result.
	if got := len(last); got != 9 {
		t.Fatalf("messages %d, want 9", got)
	}
}

func TestRunLoopCheckStopsBeforeTheCall(t *testing.T) {
	limit := errors.New("run limit")
	n := 0
	m := NewScripted(Step{Calls: []ToolCall{Call("1", "t", nil)}}, Step{Text: "never"})
	tool := NewRawTool("t", "", EmptySchema, func(context.Context, json.RawMessage) (string, error) { return "ok", nil })
	_, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{tool}, LoopConfig{
		Check: func(context.Context) error {
			n++
			if n > 1 {
				return limit
			}
			return nil
		},
	}, nil)
	if !errors.Is(err, limit) || len(m.Requests) != 1 {
		t.Fatalf("err %v, model calls %d", err, len(m.Requests))
	}
}

func TestGatewayRunLimits(t *testing.T) {
	f := newFakeGateway(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"run_limit_exceeded","message":"This run reached its spending limit ($0.50 of $0.50)."}}`)
	})
	g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "x"}).WithLabels(func(context.Context) CallLabels {
		return CallLabels{Run: "r1", RunMaxCostUSD: 0.5, RunMaxTokens: 200000}
	})
	_, err := g.Generate(context.Background(), &Request{}, nil)
	if !errors.Is(err, ErrRunLimit) || errors.Is(err, ErrBudgetExceeded) || IsRetryable(err) {
		t.Fatalf("run limit: %v", err)
	}
	if msg, ok := GatewayMessage(err); !ok || msg != "This run reached its spending limit ($0.50 of $0.50)." {
		t.Fatalf("message %q %v", msg, ok)
	}
	h := f.calls[0].header
	if h.Get("X-Run-Max-Cost-USD") != "0.5" || h.Get("X-Run-Max-Tokens") != "200000" || h.Get("X-Run-ID") != "r1" {
		t.Fatalf("headers %v", h)
	}
}
