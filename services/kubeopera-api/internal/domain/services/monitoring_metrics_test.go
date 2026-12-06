package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type promFake struct {
	mu      sync.Mutex
	queries []string
	values  map[int64]float64
	err     error
}

func (p *promFake) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) (map[int64]float64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queries = append(p.queries, q)
	return p.values, p.err
}

type envFake struct{ vcs []ports.VClusterNamespace }

func (e envFake) VClusterNamespaces(context.Context, string) ([]ports.VClusterNamespace, error) {
	return e.vcs, nil
}
func (envFake) RunningPods(context.Context, string) ([]ports.HostPod, error)     { return nil, nil }
func (envFake) BoundVolumes(context.Context, string) ([]ports.HostVolume, error) { return nil, nil }

type appsFake struct{ apps map[string]*models.App }

func (a appsFake) FindByID(_ context.Context, id, tenantID string) (*models.App, error) {
	app, ok := a.apps[id]
	if !ok || app.TenantID != tenantID {
		return nil, errors.New("not found")
	}
	return app, nil
}
func (appsFake) Create(context.Context, *models.App) error { return nil }
func (appsFake) FindAll(context.Context, ports.AppFilter) ([]*models.App, int, error) {
	return nil, 0, nil
}
func (appsFake) Update(context.Context, *models.App, string) error { return nil }
func (appsFake) UpdateDomain(context.Context, string, string, string, string) error {
	return nil
}
func (appsFake) Delete(context.Context, string, string) error { return nil }

var twoEnvs = envFake{vcs: []ports.VClusterNamespace{
	{CRName: "cs-1-dev", HostNamespace: "vcluster-dev"},
	{CRName: "cs-1-prod", HostNamespace: "vcluster-prod"},
}}

func newMetricsService(prom *promFake, apps map[string]*models.App) *MonitoringMetricsService {
	s := NewMonitoringMetricsService(prom, twoEnvs, appsFake{apps: apps})
	s.now = func() time.Time { return time.Date(2026, 11, 17, 12, 7, 30, 0, time.UTC) }
	return s
}

func TestMetricsPinsEveryQueryToTheCloudspaceNamespaces(t *testing.T) {
	prom := &promFake{values: map[int64]float64{}}
	rep, err := newMetricsService(prom, nil).Metrics(context.Background(), "t1", "cs-1", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Range != "24h" || rep.StepSecs != 900 {
		t.Fatalf("default range: got %s/%d", rep.Range, rep.StepSecs)
	}
	if len(prom.queries) != 8 {
		t.Fatalf("want 8 queries, got %d", len(prom.queries))
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `"^(?:vcluster-dev|vcluster-prod)$"`) {
			t.Errorf("query not pinned to the cloudspace's namespaces: %s", q)
		}
	}
}

func TestMetricsForOneEnvironmentAndUnknownEnvironment(t *testing.T) {
	prom := &promFake{values: map[int64]float64{}}
	s := newMetricsService(prom, nil)
	if _, err := s.Metrics(context.Background(), "t1", "cs-1", "vcluster-prod", "", "1h"); err != nil {
		t.Fatal(err)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `"^(?:vcluster-prod)$"`) || strings.Contains(q, "vcluster-dev") {
			t.Errorf("query not narrowed to vcluster-prod: %s", q)
		}
	}
	if _, err := s.Metrics(context.Background(), "t1", "cs-1", "vcluster-other-tenant", "", "1h"); !errors.Is(err, ErrUnknownEnvironment) {
		t.Fatalf("another namespace must be refused, got %v", err)
	}
}

func TestMetricsForOneAppUsesItsSyncedObjectsAndRefusesOthers(t *testing.T) {
	apps := map[string]*models.App{
		"a1": {ID: "a1", Name: "shop", Namespace: "shop.v2", TenantID: "t1", CloudSpaceID: "cs-1", TenantCRName: "cs-1-prod"},
		"a2": {ID: "a2", Name: "other", Namespace: "other", TenantID: "t2", CloudSpaceID: "cs-9"},
		"a3": {ID: "a3", Name: "elsewhere", Namespace: "elsewhere", TenantID: "t1", CloudSpaceID: "cs-2"},
	}
	prom := &promFake{values: map[int64]float64{}}
	s := newMetricsService(prom, apps)
	rep, err := s.Metrics(context.Background(), "t1", "cs-1", "", "a1", "6h")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scope.AppName != "shop" || rep.Scope.Environment != "vcluster-prod" {
		t.Fatalf("scope: %+v", rep.Scope)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `"^(?:vcluster-prod)$"`) {
			t.Errorf("app query not pinned to its environment: %s", q)
		}
		// The dot in the namespace is escaped, so it can't match other apps.
		if !strings.Contains(q, `".+-x-shop\\.v2-x-.+"`) {
			t.Errorf("app query doesn't select the app's synced objects: %s", q)
		}
	}
	for _, id := range []string{"a2", "a3", "missing"} {
		if _, err := s.Metrics(context.Background(), "t1", "cs-1", "", id, "6h"); !errors.Is(err, ErrUnknownApp) {
			t.Errorf("app %s must be refused, got %v", id, err)
		}
	}
	if _, err := s.Metrics(context.Background(), "t1", "cs-1", "vcluster-dev", "a1", "6h"); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("app outside the chosen environment must be refused, got %v", err)
	}
}

func TestMetricsKeepsGapsAsNullAndRejectsUnknownRanges(t *testing.T) {
	// 12:07:30 truncated to a 1 min step: 61 points from 11:07 to 12:07.
	end := time.Date(2026, 11, 17, 12, 7, 0, 0, time.UTC).Unix()
	prom := &promFake{values: map[int64]float64{end: 42}}
	s := newMetricsService(prom, nil)
	rep, err := s.Metrics(context.Background(), "t1", "cs-1", "", "", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Timestamps) != 61 || rep.Timestamps[60] != end {
		t.Fatalf("timeline: %d points ending %d", len(rep.Timestamps), rep.Timestamps[len(rep.Timestamps)-1])
	}
	p95 := rep.Series[SeriesLatencyP95]
	if p95[0] != nil || p95[60] == nil || *p95[60] != 42 {
		t.Fatalf("want a gap then 42, got first=%v last=%v", p95[0], p95[60])
	}
	if _, err := s.Metrics(context.Background(), "t1", "cs-1", "", "", "90d"); !errors.Is(err, ErrInvalidRange) {
		t.Fatalf("want ErrInvalidRange, got %v", err)
	}
}

func TestMetricsWhenPrometheusIsDown(t *testing.T) {
	prom := &promFake{err: errors.New("connection refused")}
	rep, err := newMetricsService(prom, nil).Metrics(context.Background(), "t1", "cs-1", "", "", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Available || rep.Reason == "" {
		t.Fatalf("want unavailable with a reason, got %+v", rep)
	}
	if strings.Contains(rep.Reason, "connection refused") {
		t.Fatal("internal errors must not reach tenants")
	}
}

func TestErrorRateQueriesKeepZeroWhenThereAreNoErrors(t *testing.T) {
	q := buildMetricQueries(selectorsFor([]string{"ns"}, ""), 5*time.Minute)[SeriesErrors5xx]
	if !strings.Contains(q, `status=~"5.."`) || !strings.Contains(q, "or vector(0)") || !strings.Contains(q, "[300s]") {
		t.Fatalf("unexpected 5xx query: %s", q)
	}
}
