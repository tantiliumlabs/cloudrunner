// Canonical test for pkg/entitlements, synced alongside client.go by
// scripts/sync-shared-packages.sh so it runs in every consumer's CI.
package entitlements

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func intp(v int) *int { return &v }

func TestCheckLimit(t *testing.T) {
	ent := &Entitlements{Plan: "starter", PlanDisplayName: "Starter", UpgradeURL: "https://x/account",
		Limits: Limits{CloudSpaces: intp(1), Apps: intp(2), TeamSeats: nil}}

	tests := []struct {
		resource string
		current  int
		denied   bool
	}{
		{ResourceCloudSpaces, 0, false},
		{ResourceCloudSpaces, 1, true},
		{ResourceApps, 1, false},
		{ResourceApps, 2, true},
		{ResourceApps, 5, true}, // already over (e.g. after a downgrade)
		{ResourceTeamSeats, 1000, false},
		{"unknown", 99, false},
	}
	for _, tc := range tests {
		d := ent.CheckLimit(tc.resource, tc.current)
		if (d != nil) != tc.denied {
			t.Fatalf("%s at %d: denied=%v", tc.resource, tc.current, d != nil)
		}
	}
	d := ent.CheckLimit(ResourceCloudSpaces, 1)
	if d.Limit != 1 || d.UpgradeURL != "https://x/account" || !strings.Contains(d.Error(), "Starter plan includes 1 CloudSpace.") {
		t.Fatalf("got %+v %q", d, d.Error())
	}
}

func TestCheckFeature(t *testing.T) {
	ent := &Entitlements{Plan: "pro", PlanDisplayName: "Pro", Features: []string{FeatureCustomDomains}}
	if ent.CheckFeature(FeatureCustomDomains) != nil {
		t.Fatal("included feature denied")
	}
	d := ent.CheckFeature(FeatureSSO)
	if d == nil || d.Feature != FeatureSSO || !strings.Contains(d.Error(), "SSO/SAML are not included in the Pro plan") {
		t.Fatalf("got %+v", d)
	}
}

func TestWriteDenial(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteDenial(rec, &Denial{Resource: ResourceApps, Limit: 2, Current: 2, Plan: "starter", UpgradeURL: "https://x/account"})
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("code %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != float64(402) || body["resource"] != "apps" || body["upgrade_url"] != "https://x/account" || body["message"] == "" {
		t.Fatalf("body %v", body)
	}
}

func TestClientCachesAndForwardsToken(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/v1/billing/entitlements" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"tenant_id":"t1","plan":"pro","limits":{"cloudspaces":5,"apps":null,"team_seats":10},"features":["custom_domains"]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/", time.Minute)
	now := time.Now()
	c.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		ent, err := c.Get(context.Background(), "t1", "Bearer tok")
		if err != nil {
			t.Fatal(err)
		}
		if ent.Plan != "pro" || *ent.Limits.CloudSpaces != 5 || ent.Limits.Apps != nil {
			t.Fatalf("got %+v", ent)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("want 1 call within ttl, got %d", calls.Load())
	}

	now = now.Add(2 * time.Minute)
	if _, err := c.Get(context.Background(), "t1", "Bearer tok"); err != nil || calls.Load() != 2 {
		t.Fatalf("expired entry must refetch: calls=%d err=%v", calls.Load(), err)
	}

	c.Invalidate("t1")
	if _, err := c.Get(context.Background(), "t1", "Bearer tok"); err != nil || calls.Load() != 3 {
		t.Fatalf("invalidate must refetch: calls=%d", calls.Load())
	}
}

func TestClientErrors(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer down.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tenant_id":"someone-else","plan":"enterprise"}`))
	}))
	defer other.Close()

	tests := []struct {
		name   string
		client *Client
		tenant string
		auth   string
	}{
		{"disabled", NewClient("", 0), "t1", "Bearer tok"},
		{"api down", NewClient(down.URL, 0), "t1", "Bearer tok"},
		{"unreachable", NewClient("http://127.0.0.1:1", 0), "t1", "Bearer tok"},
		{"no token", NewClient(down.URL, 0), "t1", ""},
		{"token for another tenant", NewClient(other.URL, 0), "t1", "Bearer tok"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.client.Get(context.Background(), tc.tenant, tc.auth); err == nil {
				t.Fatal("want error (callers fail open on it)")
			}
		})
	}
	if NewClient("", 0).Enabled() || !NewClient("http://entitlements", 0).Enabled() {
		t.Fatal("Enabled")
	}
	var nilClient *Client
	nilClient.Invalidate("t1") // must not panic
	if nilClient.Enabled() {
		t.Fatal("nil client enabled")
	}
}

func TestReportUsage(t *testing.T) {
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/billing/usage-report" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- body
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	NewClient(srv.URL, 0).ReportUsage(ctx, "Bearer tok", ResourceApps, 4)
	cancel() // the request context ending must not cancel the report
	select {
	case body := <-got:
		if body["resource"] != "apps" || body["used"] != float64(4) {
			t.Fatalf("body %v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("usage report never arrived")
	}

	if err := NewClient(srv.URL, 0).reportUsage(context.Background(), "Bearer wrong", ResourceApps, 1); err == nil {
		t.Fatal("non-2xx must be an error")
	}
	// Disabled client or missing token: nothing sent, no panic.
	NewClient("", 0).ReportUsage(context.Background(), "Bearer tok", ResourceApps, 1)
	NewClient(srv.URL, 0).ReportUsage(context.Background(), "", ResourceApps, 1)
}

func TestHasLimit(t *testing.T) {
	ent := &Entitlements{Limits: Limits{CloudSpaces: intp(1)}}
	if !ent.HasLimit(ResourceCloudSpaces) || ent.HasLimit(ResourceApps) || ent.HasLimit("gpus") {
		t.Fatal("HasLimit")
	}
}
