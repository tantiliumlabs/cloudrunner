package llm

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestRunLoopCheckpointsAndResumes(t *testing.T) {
	var seen []string
	tool := NewRawTool("t", "", EmptySchema, func(ctx context.Context, _ json.RawMessage) (string, error) {
		c, ok := ToolCallFrom(ctx)
		if !ok {
			t.Fatal("tool call not in context")
		}
		seen = append(seen, c.ID)
		return "ok", nil
	})
	type cp struct {
		msgs []Message
		it   int
	}
	var cps []cp
	cfg := LoopConfig{Checkpoint: func(m []Message, it int) { cps = append(cps, cp{m, it}) }}
	// First attempt: the model asks for a tool, then the provider fails.
	m := NewScripted(
		Step{Calls: []ToolCall{Call("call-1", "t", nil)}},
		Step{Err: errors.New("provider down")},
	)
	if _, err := RunLoop(context.Background(), m, Request{Messages: []Message{UserText("go")}}, []Tool{tool}, cfg, nil); err == nil {
		t.Fatal("want the provider error")
	}
	if len(cps) != 2 || len(cps[0].msgs) != 2 || len(cps[1].msgs) != 3 || cps[0].it != 1 || cps[1].it != 1 {
		t.Fatalf("checkpoints %+v", cps)
	}

	// Resume from the checkpoint taken before the tools ran: the same call
	// is replayed, the model is not asked for that turn again, and the
	// earlier model call counts.
	seen = nil
	m2 := NewScripted(Step{Text: "done"})
	res, err := RunLoop(context.Background(), m2, Request{Messages: cps[0].msgs}, []Tool{tool},
		LoopConfig{PriorIterations: cps[0].it, MaxIterations: 2}, nil)
	if err != nil || res.Text() != "done" || res.Iterations != 2 {
		t.Fatalf("resume: err %v res %+v", err, res)
	}
	if len(seen) != 1 || seen[0] != "call-1" {
		t.Fatalf("replayed calls %v", seen)
	}
	if got := len(m2.Requests[0].Messages); got != 3 {
		t.Fatalf("model saw %d messages, want 3", got)
	}

	// Resume from a conversation whose last turn already answered.
	done := append(append([]Message(nil), cps[1].msgs...), Message{Role: RoleAssistant, Parts: []Part{{Kind: PartText, Text: "answer"}}})
	res, err = RunLoop(context.Background(), NewScripted(), Request{Messages: done}, []Tool{tool}, LoopConfig{PriorIterations: 2}, nil)
	if err != nil || res.Text() != "answer" || res.Stop != StopEnd {
		t.Fatalf("finished resume: err %v res %+v", err, res)
	}

	// Prior iterations use up the limit.
	_, err = RunLoop(context.Background(), NewScripted(Step{Text: "x"}), Request{Messages: cps[1].msgs}, []Tool{tool}, LoopConfig{PriorIterations: 3, MaxIterations: 3}, nil)
	if !errors.Is(err, ErrMaxIterations) {
		t.Fatalf("want iteration limit, got %v", err)
	}
}

func TestEncodeMessagesKeepsRawNative(t *testing.T) {
	blocks := []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"hm","signature":"sig"}`)}
	in := []Message{
		UserText("go"),
		{Role: RoleAssistant, Parts: []Part{{Kind: PartToolCall, ToolCall: &ToolCall{ID: "1", Name: "t", Input: json.RawMessage(`{"a":1}`)}}},
			Native: &Native{Provider: "gateway", Model: "standard", Value: blocks}},
		{Role: RoleAssistant, Parts: []Part{{Kind: PartText, Text: "x"}}, Native: &Native{Provider: "other", Value: 42}},
	}
	b, err := EncodeMessages(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeMessages(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[1].ToolCalls()[0].ID != "1" || string(out[1].ToolCalls()[0].Input) != `{"a":1}` {
		t.Fatalf("decoded %+v", out)
	}
	got, ok := out[1].Native.Value.([]json.RawMessage)
	if !ok || out[1].Native.Provider != "gateway" || out[1].Native.Model != "standard" || string(got[0]) != string(blocks[0]) {
		t.Fatalf("native %+v", out[1].Native)
	}
	if out[2].Native != nil {
		t.Fatalf("non-JSON native kept: %+v", out[2].Native)
	}
}
