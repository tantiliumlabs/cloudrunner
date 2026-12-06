package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/upstream"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/core/domain"
)

// upstreams fakes incident-manager, log-gateway and anomaly-detector. The
// incident is only visible with the "Bearer owner" token, like
// incident-manager's own tenant check.
type upstreams struct {
	srv          *httptest.Server
	anomalyCalls atomic.Int32
	logQuery     atomic.Value
	incident     map[string]any
}

func newUpstreams(t *testing.T) *upstreams {
	u := &upstreams{incident: map[string]any{
		"id": "inc-1", "title": "mpayer is crashing", "severity": "critical", "status": "open",
		"namespace": "vcluster-acme", "app_id": "app-1", "app_name": "mpayer",
		"summary": "mpayer keeps crashing: it restarted 5 times, last exit code 1.",
		"summary_evidence": []map[string]string{
			{"kind": "instance", "label": "mpayer-7d9 restarted 5 times, last exit code 1", "ref": "pod/default/mpayer-7d9"},
		},
		"created_at": "2026-11-03T10:00:00Z",
	}}
	mux := http.NewServeMux()
	owner := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer owner" {
			http.Error(w, `{"error":"incident not found"}`, http.StatusNotFound)
			return false
		}
		return true
	}
	mux.HandleFunc("/api/v1/incidents/inc-1", func(w http.ResponseWriter, r *http.Request) {
		if owner(w, r) {
			_ = json.NewEncoder(w).Encode(u.incident)
		}
	})
	mux.HandleFunc("/api/v1/incidents/inc-1/timeline", func(w http.ResponseWriter, r *http.Request) {
		if owner(w, r) {
			_, _ = w.Write([]byte(`{"events":[
				{"id":"ev-0","event_type":"created","message":"Incident created","occurred_at":"2026-11-03T10:00:00Z"},
				{"id":"ev-1","event_type":"change","message":"mpayer was updated to v2 by maya@acme.test","occurred_at":"2026-11-03T09:50:00Z"},
				{"id":"ev-2","event_type":"signal","message":"mpayer keeps crashing","occurred_at":"2026-11-03T10:00:00Z"}]}`))
		}
	})
	mux.HandleFunc("/api/v1/logs/context", func(w http.ResponseWriter, r *http.Request) {
		u.logQuery.Store(r.URL.RawQuery)
		_, _ = w.Write([]byte(`{"lines":[{"timestamp":"2026-11-03T10:00:01Z","message":"panic: DATABASE_URL not set"}],"total":1}`))
	})
	mux.HandleFunc("/api/v1/anomalies", func(w http.ResponseWriter, r *http.Request) {
		u.anomalyCalls.Add(1)
		_, _ = w.Write([]byte(`[{"namespace":"vcluster-other","metric":"cpu"}]`))
	})
	mux.HandleFunc("/api/v1/logs/patterns", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"patterns":[]}`))
	})
	u.srv = httptest.NewServer(mux)
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstreams) urls() *upstream.ServiceURLs {
	return &upstream.ServiceURLs{AnomalyDetector: u.srv.URL, LogGateway: u.srv.URL, IncidentManager: u.srv.URL}
}

type memStore struct{ saved []*domain.RCAReport }

func (m *memStore) SaveReport(_ context.Context, r *domain.RCAReport) error {
	m.saved = append(m.saved, r)
	return nil
}
func (m *memStore) GetReport(_ context.Context, id string) (*domain.RCAReport, error) {
	for _, r := range m.saved {
		if r.ID == id {
			return r, nil
		}
	}
	return nil, sql.ErrNoRows
}
func (m *memStore) GetReportByIncident(_ context.Context, incidentID string) (*domain.RCAReport, error) {
	for i := len(m.saved) - 1; i >= 0; i-- {
		if m.saved[i].IncidentID == incidentID {
			return m.saved[i], nil
		}
	}
	return nil, sql.ErrNoRows
}
func (m *memStore) ListChanges(context.Context, string, int) ([]domain.ChangeEvent, error) {
	return nil, nil
}

func newTestService(u *upstreams, scoped bool, reply string) (*RCAService, *memStore, *string) {
	store := &memStore{}
	var prompt string
	s := &RCAService{repo: store, urls: u.urls(), incidentScope: scoped}
	s.complete = func(_ context.Context, p string) (string, error) {
		prompt = p
		return reply, nil
	}
	return s, store, &prompt
}

const reply = "Here you go:\n" + `{"root_cause":"The v2 release can't find its database setting, so every copy exits on start.",
 "contributing_factors":[{"factor":"v2 deployed ten minutes before","confidence":1.4,"evidence":"timing","evidence_ids":["e2","e99"]},
                         {"factor":"missing DATABASE_URL","confidence":0.8,"evidence":"log line","evidence_ids":["e4"]}],
 "confidence":0.8}`

func TestIncidentScopedRCAUsesOnlyTheIncidentsOwnData(t *testing.T) {
	u := newUpstreams(t)
	s, store, prompt := newTestService(u, true, reply)

	report, err := s.RunRCA(context.Background(), "inc-1", Caller{Authorization: "Bearer owner", Customer: true})
	if err != nil {
		t.Fatal(err)
	}
	if u.anomalyCalls.Load() != 0 {
		t.Fatal("cluster-wide anomalies were read for an incident-scoped report")
	}
	if strings.Contains(*prompt, "vcluster-other") {
		t.Fatal("another tenant's data reached the prompt")
	}
	if q, _ := u.logQuery.Load().(string); q != "namespace=vcluster-acme&service=mpayer" {
		t.Fatalf("log query = %q", q)
	}
	if report.Scope != domain.ScopeIncident || len(store.saved) != 1 {
		t.Fatalf("scope=%q saved=%d", report.Scope, len(store.saved))
	}

	// e1 incident evidence, e2 change, e3 signal ("created" is skipped), e4 logs.
	kinds := []string{}
	for _, e := range report.Evidence {
		kinds = append(kinds, e.ID+":"+e.Kind)
	}
	if got := strings.Join(kinds, " "); got != "e1:instance e2:change e3:signal e4:logs" {
		t.Fatalf("evidence = %s", got)
	}
	if !strings.Contains(*prompt, "[e4] (logs) 1 recent log lines from mpayer") || !strings.Contains(*prompt, "panic: DATABASE_URL not set") {
		t.Fatalf("prompt is missing the logs:\n%s", *prompt)
	}

	f := report.ContributingFactors
	if len(f) != 2 || strings.Join(f[0].EvidenceIDs, ",") != "e2" || f[0].Confidence != 1 {
		t.Fatalf("made-up evidence id kept or confidence not clamped: %+v", f[0])
	}
}

func TestTenantCannotAnalyseAnotherTenantsIncident(t *testing.T) {
	u := newUpstreams(t)
	s, store, _ := newTestService(u, true, reply)

	_, err := s.RunRCA(context.Background(), "inc-1", Caller{Authorization: "Bearer someone-else", Customer: true})
	if !errors.Is(err, ErrIncidentNotFound) {
		t.Fatalf("err = %v, want ErrIncidentNotFound", err)
	}
	if u.anomalyCalls.Load() != 0 || len(store.saved) != 0 {
		t.Fatal("analysis ran anyway")
	}
}

func TestTenantNeverGetsTheClusterWideView(t *testing.T) {
	u := newUpstreams(t)
	u.incident["namespace"] = ""
	s, _, _ := newTestService(u, true, reply)

	report, err := s.RunRCA(context.Background(), "inc-1", Caller{Authorization: "Bearer owner", Customer: true})
	if err != nil {
		t.Fatal(err)
	}
	if u.anomalyCalls.Load() != 0 || report.Scope != domain.ScopeIncident {
		t.Fatalf("tenant got cluster-wide signals: scope=%q", report.Scope)
	}
}

func TestStaffKeepTheClusterViewForIncidentsWithoutANamespace(t *testing.T) {
	u := newUpstreams(t)
	u.incident["namespace"] = ""
	s, _, _ := newTestService(u, true, reply)

	report, err := s.RunRCA(context.Background(), "inc-1", Caller{Authorization: "Bearer owner"})
	if err != nil {
		t.Fatal(err)
	}
	if u.anomalyCalls.Load() != 1 || report.Scope != domain.ScopeCluster {
		t.Fatalf("anomaly calls=%d scope=%q", u.anomalyCalls.Load(), report.Scope)
	}
}

func TestFlagOffKeepsTheOriginalAnalysis(t *testing.T) {
	u := newUpstreams(t)
	s, _, prompt := newTestService(u, false, reply)

	report, err := s.RunRCA(context.Background(), "inc-1", Caller{Authorization: "Bearer someone-else", Customer: true})
	if err != nil {
		t.Fatal(err)
	}
	if u.anomalyCalls.Load() != 1 || report.Scope != domain.ScopeCluster || len(report.Evidence) != 0 {
		t.Fatalf("flag off changed the analysis: anomalies=%d scope=%q", u.anomalyCalls.Load(), report.Scope)
	}
	if !strings.Contains(*prompt, "## Recent Anomalies") {
		t.Fatal("original prompt not used")
	}
}

func TestReportByIncidentChecksTheTenant(t *testing.T) {
	u := newUpstreams(t)
	// The route is new, so tenants are checked even with the flag off.
	s, store, _ := newTestService(u, false, reply)
	store.saved = append(store.saved, &domain.RCAReport{ID: "r1", IncidentID: "inc-1"})
	ctx := context.Background()

	if _, err := s.ReportByIncident(ctx, "inc-1", Caller{Authorization: "Bearer someone-else", Customer: true}); !errors.Is(err, ErrIncidentNotFound) {
		t.Fatalf("other tenant: err = %v", err)
	}
	if r, err := s.ReportByIncident(ctx, "inc-1", Caller{Authorization: "Bearer owner", Customer: true}); err != nil || r.ID != "r1" {
		t.Fatalf("owner: report=%v err=%v", r, err)
	}
	if _, err := s.ReportByIncident(ctx, "inc-2", Caller{}); !errors.Is(err, ErrReportNotFound) {
		t.Fatalf("no report: err = %v", err)
	}
}

func TestGetReportHidesOtherTenantsReportsWhenScoped(t *testing.T) {
	u := newUpstreams(t)
	s, store, _ := newTestService(u, true, reply)
	store.saved = append(store.saved, &domain.RCAReport{ID: "r1", IncidentID: "inc-1"})
	ctx := context.Background()

	if _, err := s.GetReport(ctx, "r1", Caller{Authorization: "Bearer someone-else", Customer: true}); !errors.Is(err, ErrReportNotFound) {
		t.Fatalf("other tenant: err = %v", err)
	}
	if _, err := s.GetReport(ctx, "r1", Caller{Authorization: "Bearer staff"}); err != nil {
		t.Fatalf("staff: %v", err)
	}
}
