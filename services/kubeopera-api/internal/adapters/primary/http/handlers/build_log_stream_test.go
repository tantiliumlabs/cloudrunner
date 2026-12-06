package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"
)

// fakeBuildService plays a build through the steps given: each log read
// moves to the next step.
type fakeBuildService struct {
	mu    sync.Mutex
	steps []struct{ status, logs string }
	at    int
}

func (f *fakeBuildService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Api-Key") != "k" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/v1/builds/b1") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	step := f.steps[f.at]
	if strings.HasSuffix(r.URL.Path, "/logs") {
		if f.at < len(f.steps)-1 {
			f.at++
		}
		if step.logs == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"logs": step.logs})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"status": step.status})
}

type sseEvent struct{ id, event, data string }

func parseSSE(body string) []sseEvent {
	var out []sseEvent
	for _, block := range strings.Split(body, "\n\n") {
		var e sseEvent
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "id: "):
				e.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				e.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				e.data = strings.TrimPrefix(line, "data: ")
			}
		}
		if e.event != "" {
			out = append(out, e)
		}
	}
	return out
}

func streamBuild(t *testing.T, upstream http.Handler, buildID, lastEventID string) *httptest.ResponseRecorder {
	t.Helper()
	old := buildStreamPoll
	buildStreamPoll = time.Millisecond
	t.Cleanup(func() { buildStreamPoll = old })

	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	h := NewBuildHandler(srv.URL, "k", nil, zap.NewNop())

	req := httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+buildID+"/logs/stream", nil)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", buildID)
	ctx, cancel := context.WithTimeout(context.WithValue(req.Context(), chi.RouteCtxKey, rc), 5*time.Second)
	t.Cleanup(cancel)
	rec := httptest.NewRecorder()
	h.StreamBuildLogs(rec, req.WithContext(ctx))
	return rec
}

func TestStreamBuildLogsSendsOnlyNewTextUntilTheBuildEnds(t *testing.T) {
	fake := &fakeBuildService{steps: []struct{ status, logs string }{
		{"queued", ""},
		{"building", "step 1\n"},
		{"building", "step 1\nstep 2\n"},
		{"succeeded", "step 1\nstep 2\ndone\n"},
	}}
	rec := streamBuild(t, fake, "b1", "")

	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	var text strings.Builder
	var statuses []string
	events := parseSSE(rec.Body.String())
	for _, e := range events {
		switch e.event {
		case "log":
			var d struct{ Text string }
			_ = json.Unmarshal([]byte(e.data), &d)
			text.WriteString(d.Text)
		case "status":
			var d struct{ Status string }
			_ = json.Unmarshal([]byte(e.data), &d)
			statuses = append(statuses, d.Status)
		}
	}
	if text.String() != "step 1\nstep 2\ndone\n" {
		t.Errorf("log text %q", text.String())
	}
	if strings.Join(statuses, ",") != "queued,building,succeeded" {
		t.Errorf("statuses %v", statuses)
	}
	last := events[len(events)-1]
	if last.event != "end" || !strings.Contains(last.data, "succeeded") {
		t.Errorf("last event %+v", last)
	}
}

func TestStreamBuildLogsResumesFromLastEventID(t *testing.T) {
	fake := &fakeBuildService{steps: []struct{ status, logs string }{
		{"failed", "step 1\nboom\n"},
	}}
	rec := streamBuild(t, fake, "b1", "7") // "step 1\n" already seen

	for _, e := range parseSSE(rec.Body.String()) {
		if e.event == "log" {
			if !strings.Contains(e.data, `"boom\n"`) || strings.Contains(e.data, "step 1") || e.id != "12" {
				t.Errorf("resumed log event %+v", e)
			}
			return
		}
	}
	t.Fatal("no log event")
}

func TestStreamBuildLogsResetsWhenTheLogRestarts(t *testing.T) {
	fake := &fakeBuildService{steps: []struct{ status, logs string }{
		{"building", "first attempt, long line\n"},
		{"succeeded", "retry\n"},
	}}
	events := parseSSE(streamBuild(t, fake, "b1", "").Body.String())
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.event)
	}
	if got := strings.Join(kinds, ","); got != "status,log,status,reset,log,end" {
		t.Errorf("events %s", got)
	}
}

func TestStreamBuildLogsUnknownBuildIsAPlain404(t *testing.T) {
	rec := streamBuild(t, &fakeBuildService{steps: []struct{ status, logs string }{{"queued", ""}}}, "other", "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Header().Get("Content-Type"), "event-stream") {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
