package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// turn streams events, then answers.
type turn struct {
	llm.Model
	events []llm.Event
	resp   *llm.Response
	err    error
}

func (t turn) Generate(_ context.Context, _ *llm.Request, onEvent func(llm.Event)) (*llm.Response, error) {
	for _, e := range t.events {
		onEvent(e)
	}
	return t.resp, t.err
}

func record(t *testing.T, m turn) ([]*domain.AgentMessage, int) {
	t.Helper()
	// Cancelled: what was said must be kept through a shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repo, passed := &memRepo{}, 0
	rec := recordingModel{Model: m, run: &domain.AgentRun{ID: "r1", Attempts: 2}, repo: repo}
	resp, err := rec.Generate(ctx, &llm.Request{}, func(llm.Event) { passed++ })
	if resp != m.resp || !errors.Is(err, m.err) {
		t.Fatalf("got %v, %v", resp, err)
	}
	return repo.msgs, passed
}

func TestRecordsATurn(t *testing.T) {
	msgs, passed := record(t, turn{
		events: []llm.Event{{Kind: llm.EventThinking, Text: "let me "}, {Kind: llm.EventThinking, Text: "look\x00"}, {Kind: llm.EventText, Text: "partial"}},
		resp:   &llm.Response{Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Kind: llm.PartText, Text: "the answer"}}}},
	})
	if passed != 3 || len(msgs) != 2 {
		t.Fatalf("passed %d, msgs %+v", passed, msgs)
	}
	th, said := msgs[0], msgs[1]
	if th.Role != domain.MessageThinking || th.Content != "let me look" || th.RunID != "r1" || th.Attempt != 2 {
		t.Errorf("thinking: %+v", th)
	}
	if said.Role != domain.MessageAssistant || said.Content != "the answer" || !th.CreatedAt.Before(said.CreatedAt) {
		t.Errorf("answer: %+v", said)
	}
}

func TestRecordsWhatAFailedCallSaid(t *testing.T) {
	msgs, _ := record(t, turn{events: []llm.Event{{Kind: llm.EventText, Text: "I was say"}}, err: errors.New("cut off")})
	if len(msgs) != 1 || msgs[0].Content != "I was say" {
		t.Fatalf("msgs %+v", msgs)
	}
	// A turn with nothing to say (only tool calls) stores nothing.
	if msgs, _ = record(t, turn{resp: &llm.Response{}}); len(msgs) != 0 {
		t.Fatalf("msgs %+v", msgs)
	}
}

func TestStorable(t *testing.T) {
	if got := storable("a\x00b\xffc"); got != "abc" {
		t.Errorf("got %q", got)
	}
	if got := storable(strings.Repeat("é", maxStored)); len(got) > maxStored+20 || !strings.HasSuffix(got, "[cut short]") {
		t.Errorf("length %d", len(got))
	}
}
