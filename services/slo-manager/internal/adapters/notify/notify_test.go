package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEmailAndSlack(t *testing.T) {
	var got []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		got = append(got, m)
		paths = append(paths, r.URL.Path)
	}))
	defer srv.Close()
	all := All{Email{BaseURL: srv.URL + "/api/notifications/", To: []string{"a@x.io", "b@x.io"}}, Slack{WebhookURL: srv.URL + "/hook"}}
	if err := all.Notify(context.Background(), "Subject", "Body"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || paths[0] != "/api/notifications/send" || got[0]["recipient"] != "a@x.io" || got[1]["recipient"] != "b@x.io" || paths[2] != "/hook" || got[2]["text"] != "*Subject*\nBody" {
		t.Fatalf("paths %v payloads %v", paths, got)
	}
}

func TestFailuresAreReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	if err := (Slack{WebhookURL: srv.URL}).Notify(context.Background(), "s", "b"); err == nil {
		t.Fatal("want an error")
	}
}

func TestEmailSendsTheAPIKey(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-API-Key")
	}))
	defer srv.Close()

	if err := (Email{BaseURL: srv.URL, APIKey: "slo-key", To: []string{"a@b.test"}}).Notify(context.Background(), "s", "b"); err != nil {
		t.Fatal(err)
	}
	if got != "slo-key" {
		t.Fatalf("X-API-Key = %q", got)
	}
}
