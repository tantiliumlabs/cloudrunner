package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
)

type historyRepo struct{ ports.RunRepository }

func (historyRepo) GetRun(_ context.Context, id string) (*domain.AgentRun, error) {
	if id != "r1" {
		return nil, errors.New("no rows")
	}
	return &domain.AgentRun{ID: id, TenantID: "acme", Status: domain.RunStatusFailed}, nil
}

var base = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func (historyRepo) ListMessages(context.Context, string) ([]*domain.AgentMessage, error) {
	return []*domain.AgentMessage{
		{Role: domain.MessageThinking, Content: "hmm", CreatedAt: base},
		{Role: domain.MessageAssistant, Content: "done", CreatedAt: base.Add(2 * time.Second)},
	}, nil
}

func (historyRepo) ListToolCalls(context.Context, string) ([]*domain.AgentToolCall, error) {
	return []*domain.AgentToolCall{{ToolName: "get_pods", Output: "no", IsError: true, CreatedAt: base.Add(time.Second)}}, nil
}

// silent is a broadcaster that never sends anything.
type silent struct{}

func (silent) NewSink(string) (chan<- domain.SSEEvent, func()) { return nil, nil }
func (silent) Subscribe(string) <-chan domain.SSEEvent         { return make(chan domain.SSEEvent) }
func (silent) Unsubscribe(string, <-chan domain.SSEEvent)      {}

func get(t *testing.T, path, tok string) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handler{svc: services.NewRunService(historyRepo{}, nil, silent{})}
	r := chi.NewRouter()
	r.Use(authMiddleware.RequireAuth(authMiddleware.NewJWTAuth(testSecret)))
	r.Get("/runs/{id}/history", h.runHistory)
	r.Get("/runs/{id}/stream", h.streamRun)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+tok)
	r.ServeHTTP(w, req)
	if ctx.Err() != nil {
		t.Fatalf("%s never ended", path)
	}
	return w
}

func TestRunHistory(t *testing.T) {
	staff := token(t, "super_admin", "")
	w := get(t, "/runs/r1/history", staff)
	var steps []domain.RunStep
	if err := json.Unmarshal(w.Body.Bytes(), &steps); err != nil || len(steps) != 3 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if steps[0].Type != "thinking" || steps[1].Type != "tool" || !steps[1].IsError || steps[2].Type != "text" {
		t.Errorf("out of order: %+v", steps)
	}
	for id, tok := range map[string]string{
		"r1": token(t, "customer", "other"),
		"r2": staff,
	} {
		if w := get(t, "/runs/"+id+"/history", tok); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", id, w.Code)
		}
	}
	if w := get(t, "/runs/r1/history", token(t, "customer", "acme")); w.Code != http.StatusOK {
		t.Errorf("owner: %d", w.Code)
	}
}

// Opening the stream of a run that has ended must end too, not wait forever.
func TestStreamOfAnEndedRunEnds(t *testing.T) {
	w := get(t, "/runs/r1/stream", token(t, "super_admin", ""))
	if b := w.Body.String(); !strings.Contains(b, `"type":"done"`) || !strings.Contains(b, `"status":"failed"`) {
		t.Errorf("got %q", b)
	}
}
