package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

func TestPagerDuty_TriggerThenResolveShareTheDedupKey(t *testing.T) {
	var got []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]interface{}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		got = append(got, m)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	s := New().WithPagerDutyURL(srv.URL)
	msg := ports.NotificationMessage{Pipeline: "orders-etl", Run: "dp-orders-etl-x", Phase: "Failed", FailedStep: "transform", Reason: "exit code 2", DedupKey: "k1"}
	if err := s.PagerDuty(context.Background(), "rk", msg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.PagerDuty(context.Background(), "rk", msg, true); err != nil {
		t.Fatal(err)
	}
	if got[0]["event_action"] != "trigger" || got[1]["event_action"] != "resolve" || got[0]["dedup_key"] != got[1]["dedup_key"] {
		t.Fatalf("events = %v", got)
	}
	if !strings.Contains(got[0]["payload"].(map[string]interface{})["summary"].(string), "at step transform") {
		t.Fatalf("summary = %v", got[0]["payload"])
	}
}

func TestSlack_OnlyPostsToSlack(t *testing.T) {
	err := New().Slack(context.Background(), "https://attacker.example.com/hook", ports.NotificationMessage{Pipeline: "p", Phase: "Failed"})
	if err == nil {
		t.Fatal("a non-Slack URL must be refused (the secret value isn't trusted)")
	}
}
