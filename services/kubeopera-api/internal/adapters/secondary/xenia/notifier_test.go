package xenia

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendEmail(t *testing.T) {
	var path string
	var got map[string]any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	n := NewNotifier(srv.URL + "/api/notifications/")

	if err := n.SendEmail(context.Background(), "a@x.test", "Subject", "Body", "budget_alert"); err != nil {
		t.Fatal(err)
	}
	if path != "/api/notifications/send" || got["type"] != "EMAIL" || got["recipient"] != "a@x.test" || got["subject"] != "Subject" || got["content"] != "Body" {
		t.Fatalf("path %q, payload %v", path, got)
	}
	status = http.StatusBadGateway
	if err := n.SendEmail(context.Background(), "a@x.test", "Subject", "Body", "budget_alert"); err == nil {
		t.Fatal("want an error on a non-2xx answer")
	}
}
