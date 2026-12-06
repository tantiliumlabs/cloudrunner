package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

type fakeChatter struct {
	err    error
	caller domain.ChatCaller
}

func (f *fakeChatter) Chat(_ context.Context, c domain.ChatCaller, h []domain.ChatMessage, emit func(domain.ChatEvent)) (int64, error) {
	f.caller = c
	emit(domain.ChatEvent{Type: "tool_start", Tool: "get_cluster_health"})
	emit(domain.ChatEvent{Type: "tool_end", Tool: "get_cluster_health"})
	emit(domain.ChatEvent{Type: "text", Text: "ok " + h[len(h)-1].Content})
	return 10, f.err
}

func runChat(t *testing.T, f *fakeChatter, body string) []domain.ChatEvent {
	t.Helper()
	h := &Handler{chatter: f}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer staff")
	w := httptest.NewRecorder()
	h.chat(w, req)
	if ct := w.Header().Get("Content-Type"); body != "{" && ct != "application/x-ndjson" {
		t.Fatalf("content type %q (status %d)", ct, w.Code)
	}
	var out []domain.ChatEvent
	sc := bufio.NewScanner(w.Body)
	for sc.Scan() {
		var e domain.ChatEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, e)
	}
	return out
}

func TestChatStreamsNDJSON(t *testing.T) {
	f := &fakeChatter{}
	events := runChat(t, f, `{"messages":[{"role":"user","content":"hi"}]}`)
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	if fmt.Sprint(types) != "[tool_start tool_end text done]" || events[2].Text != "ok hi" {
		t.Fatalf("events %+v", events)
	}
	if f.caller.Customer || f.caller.Authorization != "Bearer staff" {
		t.Fatalf("caller %+v", f.caller)
	}
}

func TestChatErrorsAreSafe(t *testing.T) {
	cases := map[error]string{
		fmt.Errorf("%w: role %q", domain.ErrBadChat, "system"):      `bad chat request: role "system"`,
		&domain.UserError{Msg: "Quota exceeded."}:                   "Quota exceeded.",
		errors.New("anthropic: status 500: internal secret detail"): "The assistant could not answer right now. Please try again.",
	}
	for err, want := range cases {
		events := runChat(t, &fakeChatter{err: err}, `{"messages":[{"role":"user","content":"hi"}]}`)
		last := events[len(events)-1]
		if last.Type != "error" || last.Message != want {
			t.Errorf("%v: got %+v", err, last)
		}
	}
}

func TestChatRejectsBadBody(t *testing.T) {
	h := &Handler{chatter: &fakeChatter{}}
	w := httptest.NewRecorder()
	h.chat(w, httptest.NewRequest(http.MethodPost, "/api/v1/chat", strings.NewReader("{")))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
}
