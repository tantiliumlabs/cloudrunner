package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

func notice(status, prev domain.RunStatus, stages ...domain.StageRun) ports.RunNotice {
	return ports.RunNotice{
		Pipeline: &domain.Pipeline{Name: "billing", Repository: "org/repo"},
		Run: &domain.PipelineRun{ID: "r1", Status: status, Commit: "0123456789abcdef", Branch: "main",
			Message: "fix: <!channel> a & b\n\nbody", Stages: stages},
		Previous: prev,
	}
}

func TestText(t *testing.T) {
	secs := 585
	failed := notice(domain.StatusFailed, domain.StatusRunning, domain.StageRun{Name: "scan", Status: domain.StatusFailed})
	failed.Run.DurationSec = &secs
	failed.Run.StatusReason = "exit <1>"
	pr := notice(domain.StatusSuccess, domain.StatusRunning)
	pr.Run.TriggerType = domain.TriggerPR
	for name, c := range map[string]struct {
		n    ports.RunNotice
		want []string
	}{
		"started":  {notice(domain.StatusRunning, domain.StatusQueued), []string{"*billing* started", "|0123456>", "main"}},
		"approved": {notice(domain.StatusRunning, domain.StatusAwaitingApproval), []string{"approved, deploying"}},
		"waiting": {notice(domain.StatusAwaitingApproval, domain.StatusRunning,
			domain.StageRun{Name: "approve-dev", Status: domain.StatusAwaitingApproval}), []string{"waiting for approval to deploy to dev"}},
		"deployed": {notice(domain.StatusSuccess, domain.StatusRunning,
			domain.StageRun{Name: "deploy-dev", Status: domain.StatusSuccess}), []string{"deployed to dev"}},
		"pr check":  {pr, []string{"*billing* succeeded", "PR check"}},
		"failed":    {failed, []string{"failed at scan (9m45s)", "> exit &lt;1&gt;"}},
		"cancelled": {notice(domain.StatusCancelled, domain.StatusRunning), []string{"was cancelled"}},
	} {
		got := text(c.n, "https://symphony.example/ci")
		for _, w := range append(c.want, "<https://symphony.example/ci|Open in Symphony>", "&lt;!channel&gt; a &amp; b") {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q missing from:\n%s", name, w, got)
			}
		}
		if strings.Contains(got, "<!channel>") || strings.Contains(got, "body") {
			t.Errorf("%s: unescaped or untrimmed commit message:\n%s", name, got)
		}
	}
	if got := text(notice(domain.StatusQueued, ""), ""); got != "" {
		t.Errorf("queued should not be announced, got %q", got)
	}
}

func TestRun_InOrderAndRetries(t *testing.T) {
	var calls atomic.Int32
	got := make(chan string, 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var m struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		got <- m.Text
	}))
	defer srv.Close()
	n := newNotifier(srv.URL, "")
	n.gap, n.backoff = 0, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.Run(ctx)
	n.NotifyRun(notice(domain.StatusRunning, domain.StatusQueued))
	n.NotifyRun(notice(domain.StatusCancelled, domain.StatusRunning))
	for _, want := range []string{"started", "was cancelled"} {
		select {
		case m := <-got:
			if !strings.Contains(m, want) {
				t.Fatalf("got %q, want %q", m, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q message", want)
		}
	}
}

func TestSend_PermanentErrorNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "no_service", http.StatusNotFound)
	}))
	defer srv.Close()
	n := newNotifier(srv.URL, "")
	if err := n.send(context.Background(), "x"); err == nil || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls, want an error after 1", err, calls.Load())
	}
}

func TestWebhookURLNeverInErrors(t *testing.T) {
	if _, err := New("https://evil.example/SECRET", ""); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("New error = %v", err)
	}
	n := newNotifier("http://127.0.0.1:1/SECRET", "")
	n.backoff = 0
	if err := n.send(context.Background(), "x"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("send error = %v", err)
	}
}

func TestNotifyRun_NeverBlocks(t *testing.T) {
	n := newNotifier("http://127.0.0.1:1", "")
	done := make(chan struct{})
	go func() {
		for i := 0; i < queueSize+10; i++ {
			n.NotifyRun(notice(domain.StatusRunning, domain.StatusQueued))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("NotifyRun blocked on a full queue")
	}
}
