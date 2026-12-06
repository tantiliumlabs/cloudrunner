package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// livePromFake answers by the metric a query reads, at the last two steps.
type livePromFake struct {
	mu      sync.Mutex
	queries []string
	fail    string
}

func (p *livePromFake) QueryRange(_ context.Context, q string, _, end time.Time, step time.Duration) (map[int64]float64, error) {
	p.mu.Lock()
	p.queries = append(p.queries, q)
	p.mu.Unlock()
	if p.fail != "" && strings.Contains(q, p.fail) {
		return nil, errors.New("prometheus down")
	}
	var v float64
	switch {
	case strings.Contains(q, "container_cpu_usage_seconds_total"):
		v = 0.05 // cores
	case strings.Contains(q, `kube_pod_container_resource_requests{`) && strings.Contains(q, `resource="cpu"`):
		v = 0.25
	case strings.Contains(q, `kube_pod_container_resource_limits{`) && strings.Contains(q, `resource="cpu"`):
		v = 0.5
	case strings.Contains(q, "container_memory_working_set_bytes"):
		v = 64 * mib
	case strings.Contains(q, `kube_pod_container_resource_requests{`):
		v = 512 * mib
	case strings.Contains(q, `kube_pod_container_resource_limits{`):
		v = 1024 * mib
	case strings.HasPrefix(q, "100 * ("):
		v = 2.5
	case strings.Contains(q, "histogram_quantile(0.5,"):
		v = 12.4
	case strings.Contains(q, "histogram_quantile(0.95,"):
		v = 80.6
	case strings.Contains(q, "nginx_ingress_controller_requests"):
		v = 3.2
	}
	return map[int64]float64{end.Add(-step).Unix(): v / 2, end.Unix(): v}, nil
}

func TestAppLiveMetricsQueriesOnlyTheAppAndConvertsUnits(t *testing.T) {
	prom := &livePromFake{}
	s := NewMonitoringMetricsService(prom, twoEnvs, appsFake{})
	s.now = func() time.Time { return time.Date(2026, 11, 29, 9, 30, 20, 0, time.UTC) }
	app := &models.App{ID: "a1", Namespace: "m-payer", CloudSpaceID: "cs-1", TenantCRName: "cs-1-prod"}

	m, err := s.AppLiveMetrics(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Available || len(m.Timestamps) != 31 || m.StepSecs != 60 {
		t.Fatalf("available=%v points=%d step=%d", m.Available, len(m.Timestamps), m.StepSecs)
	}
	// Pinned to the app's own environment and synced objects, never the
	// cloudspace's other environment.
	for _, q := range prom.queries {
		if !strings.Contains(q, `"^(?:vcluster-prod)$"`) || !strings.Contains(q, `".+-x-m-payer-x-.+"`) {
			t.Errorf("query not pinned to the app: %s", q)
		}
		if strings.Contains(q, "vcluster-dev") {
			t.Errorf("query reaches another environment: %s", q)
		}
	}
	if m.CPU.Current != 20 || m.CPU.Request != 0.25 || m.CPU.Limit != 0.5 { // 0.05 / 0.25 cores
		t.Errorf("cpu = %+v", m.CPU)
	}
	if m.CPU.Max != 20 || m.CPU.Average != 15 {
		t.Errorf("cpu max/avg = %v/%v", m.CPU.Max, m.CPU.Average)
	}
	if m.Memory.Current != 64 || m.Memory.Request != 512 || m.Memory.Limit != 1024 {
		t.Errorf("memory = %+v", m.Memory)
	}
	if m.Requests.Rate != 3.2 || m.Errors.Rate != 2.5 || m.Latency.P50 != 12 || m.Latency.P95 != 81 {
		t.Errorf("traffic = %+v %+v %+v", m.Requests, m.Errors, m.Latency)
	}
	// History lines up with the timestamps; steps with no data stay gaps.
	h := m.CPU.History
	if len(h) != 31 || h[0] != nil || h[29] == nil || *h[29] != 10 || *h[30] != 20 {
		t.Errorf("cpu history = %v", h)
	}
}

func TestAppLiveMetricsWithoutVClusterUsesTheAppNamespace(t *testing.T) {
	prom := &livePromFake{}
	s := NewMonitoringMetricsService(prom, envFake{}, appsFake{})
	if _, err := s.AppLiveMetrics(context.Background(), &models.App{Namespace: "shop"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `namespace="shop"`) || strings.Contains(q, "-x-") {
			t.Errorf("query = %s", q)
		}
	}
}

func TestAppLiveMetricsReportsAFailedQuery(t *testing.T) {
	prom := &livePromFake{fail: "container_memory_working_set_bytes"}
	s := NewMonitoringMetricsService(prom, twoEnvs, appsFake{})
	m, err := s.AppLiveMetrics(context.Background(), &models.App{Namespace: "m-payer", CloudSpaceID: "cs-1", TenantCRName: "cs-1-dev"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Available || m.Reason == "" {
		t.Errorf("available=%v reason=%q", m.Available, m.Reason)
	}
	if m.CPU.Current == 0 {
		t.Error("the queries that worked should still be reported")
	}
}

func TestAppLiveMetricsCPUWithoutRequestIsShareOfACore(t *testing.T) {
	prom := &livePromFake{}
	s := NewMonitoringMetricsService(prom, twoEnvs, appsFake{})
	prom.fail = `resource="cpu"` // no request or limit series
	m, _ := s.AppLiveMetrics(context.Background(), &models.App{Namespace: "m-payer", CloudSpaceID: "cs-1", TenantCRName: "cs-1-dev"})
	if m.CPU.Current != 5 { // 0.05 cores = 5 % of one core
		t.Errorf("cpu = %v", m.CPU.Current)
	}
}
