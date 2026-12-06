package collector_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/collector"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
)

type fakeIngester struct {
	pts []domain.MetricSeries
	err error
}

func (f *fakeIngester) IngestMetrics(ctx context.Context, pts []domain.MetricSeries) error {
	f.pts = append(f.pts, pts...)
	return f.err
}

const promResponse = `{
  "status": "success",
  "data": {
    "result": [
      {"metric": {"namespace": "kubeopera-core", "workload": "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv"}, "value": [1700000000, "42.5"]},
      {"metric": {"namespace": "kubeopera-core", "workload": "predictive-scaler"}, "value": [1700000000, "10"]}
    ]
  }
}`

func fakePrometheus(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(promResponse))
	}))
}

func TestCollector_CollectOnce_IngestsCPUAndMemoryPoints(t *testing.T) {
	prom := fakePrometheus(t)
	defer prom.Close()

	ing := &fakeIngester{}
	c := collector.New(prom.URL, "test-cluster", time.Minute, ing)

	// Run one tick synchronously via a context that cancels right after.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	c.Run(ctx)

	// cpu_usage_pct (2 series) + memory_usage_pct (2 series) = 4 points.
	if len(ing.pts) != 4 {
		t.Fatalf("expected 4 ingested points, got %d: %+v", len(ing.pts), ing.pts)
	}
	for _, p := range ing.pts {
		if p.ClusterID != "test-cluster" {
			t.Errorf("expected cluster_id=test-cluster, got %q", p.ClusterID)
		}
		if p.Namespace == "" || p.Workload == "" {
			t.Errorf("expected non-empty namespace/workload, got %+v", p)
		}
		if p.Metric != "cpu_usage_pct" && p.Metric != "memory_usage_pct" {
			t.Errorf("unexpected metric name %q", p.Metric)
		}
	}
}

func TestCollector_CollectOnce_MissingLabels_Skipped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"namespace":"ns-only"},"value":[1700000000,"5"]}]}}`))
	}))
	defer srv.Close()

	ing := &fakeIngester{}
	c := collector.New(srv.URL, "test-cluster", time.Minute, ing)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	c.Run(ctx)

	if len(ing.pts) != 0 {
		t.Fatalf("expected series missing a workload label to be skipped, got %d points", len(ing.pts))
	}
}
