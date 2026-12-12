package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/domain"
)

type fakeRepo struct{ saved []*domain.TelemetrySnapshot }

func (f *fakeRepo) Save(_ context.Context, s *domain.TelemetrySnapshot) error {
	f.saved = append(f.saved, s)
	return nil
}
func (f *fakeRepo) SaveEvent(context.Context, *domain.ClusterEvent) error { return nil }
func (f *fakeRepo) Latest(context.Context, string) (*domain.TelemetrySnapshot, error) {
	return nil, nil
}
func (f *fakeRepo) History(context.Context, string, time.Time, time.Time, int) ([]*domain.TelemetrySnapshot, error) {
	return nil, nil
}
func (f *fakeRepo) RecentEvents(context.Context, string, int) ([]*domain.ClusterEvent, error) {
	return nil, nil
}
func (f *fakeRepo) ClusterIDs(context.Context) ([]string, error) { return nil, nil }

type fakePublisher struct{}

func (fakePublisher) Close() error { return nil }

func (fakePublisher) Publish(context.Context, *domain.TelemetryPublishMessage) error { return nil }

// The bodies are cut down from real k8s-monitor and security-api responses.
func upstream(securityStatus int) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"healthScore":97,"nodeStatus":{"totalNodes":6,"readyNodes":5},
			"podStatus":{"totalPods":136,"failedPods":2,"crashLoopingPods":["a/b"]},
			"controlPlaneStatus":{"apiServerLatency":76},
			"resourceUsage":{"clusterCPUUsage":12.25,"clusterMemoryUsage":54.8}}`))
	})
	mux.HandleFunc("/api/cost/run-rate", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hourly":0.22}`))
	})
	mux.HandleFunc("/api/v1/posture/summary", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(securityStatus)
		_, _ = w.Write([]byte(`{"overall_score":71}`))
	})
	return httptest.NewServer(mux)
}

func TestCollectAllSavesOneFullSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name         string
		status       int
		wantSecurity float64
	}{
		{"all available", http.StatusOK, 71},
		{"security-api down", http.StatusServiceUnavailable, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := upstream(tt.status)
			defer srv.Close()
			t.Setenv("K8S_MONITOR_BASE_URL", srv.URL)
			t.Setenv("SECURITY_API_BASE_URL", srv.URL)
			repo := &fakeRepo{}
			if err := NewObservabilityService(repo, fakePublisher{}, nil).CollectAll(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(repo.saved) != 1 {
				t.Fatalf("saved %d snapshots, want 1", len(repo.saved))
			}
			s := repo.saved[0]
			if s.HealthScore != 97 || s.CPUUsagePct != 12.25 || s.MemoryUsagePct != 54.8 || s.PodCount != 136 ||
				s.FailedPodCount != 2 || s.CrashLoopCount != 1 || s.NodeCount != 6 || s.ReadyNodeCount != 5 ||
				s.APIServerLatencyMs != 76 || s.EstimatedCostUSDHr != 0.22 || s.SecurityScore != tt.wantSecurity {
				t.Fatalf("got %+v", s)
			}
		})
	}
}
