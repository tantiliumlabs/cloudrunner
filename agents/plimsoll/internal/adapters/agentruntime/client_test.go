package agentruntime

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAskAndAnswer(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("no token")
		}
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"run_id":"r1","status":"pending"}`))
		case strings.HasSuffix(r.URL.Path, "/r1"):
			_, _ = w.Write([]byte(`{"status":"completed","summary":"fine","model":"m"}`))
		case strings.HasSuffix(r.URL.Path, "/r2"):
			_, _ = w.Write([]byte(`{"status":"failed"}`))
		case strings.HasSuffix(r.URL.Path, "/r3"):
			_, _ = w.Write([]byte(`{"status":"running","summary":"half an ans"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL+"/", "s3cret"), context.Background()
	if run, err := c.Ask(ctx, "host", false, "hello"); err != nil || run != "r1" {
		t.Fatal(run, err)
	}
	if got[0] != `POST /api/v1/runs {"agent_type":"capacity-reviewer","cluster_id":"host","prompt":"hello"}` {
		t.Error(got[0])
	}
	if _, err := c.Ask(ctx, "t1", true, "hello"); err != nil || !strings.Contains(got[1], `"target_namespace":"t1"`) {
		t.Error(got[1], err)
	}
	if a, err := c.Answer(ctx, "r1"); err != nil || !a.Done || a.Failed || a.Text != "fine" {
		t.Errorf("%+v %v", a, err)
	}
	if a, _ := c.Answer(ctx, "r2"); !a.Done || !a.Failed {
		t.Errorf("failed: %+v", a)
	}
	if a, _ := c.Answer(ctx, "r3"); a.Done {
		t.Errorf("running: %+v", a)
	}
	if _, err := c.Answer(ctx, "r4"); err == nil {
		t.Error("404 must be an error")
	}
	if New(" ", "x") != nil {
		t.Error("no address, no client")
	}
}
