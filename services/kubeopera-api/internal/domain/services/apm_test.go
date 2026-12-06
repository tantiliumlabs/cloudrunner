package services

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func apmApps() map[string]*models.App {
	return map[string]*models.App{
		"app-1": shopApp,
		"app-2": {ID: "app-2", Name: "blog", TenantID: "t1", CloudSpaceID: "cs-1", Namespace: "blog", TenantCRName: "cs-1-prod", Kind: models.AppKindWeb},
		"app-3": {ID: "app-3", Name: "mailer", TenantID: "t1", CloudSpaceID: "cs-1", Namespace: "mailer", TenantCRName: "cs-1-dev", Kind: models.AppKindWorker},
	}
}

func shopLabels(extra map[string]string) map[string]string {
	l := map[string]string{"exported_namespace": "vcluster-dev", "vns": "shop"}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func newAPMService(prom *seriesFake) *MonitoringMetricsService {
	s := NewMonitoringMetricsService(&promFake{values: map[int64]float64{}}, twoEnvs, appsListFake{appsFake: appsFake{apps: apmApps()}})
	s.now = func() time.Time { return time.Date(2026, 11, 18, 12, 7, 30, 0, time.UTC) }
	return s.WithAPM(prom, nil)
}

func TestAPMServicesListsEveryWebAppWithItsFigures(t *testing.T) {
	prom := &seriesFake{answer: func(q string, _ time.Time) []ports.VectorSample {
		v := func(x float64) []ports.VectorSample { return []ports.VectorSample{{Labels: shopLabels(nil), Value: x}} }
		switch {
		case strings.Contains(q, "offset"):
			return v(5)
		case strings.Contains(q, "histogram_quantile(0.95"):
			return v(180)
		case strings.Contains(q, "histogram_quantile"):
			return v(90)
		case strings.Contains(q, `status=~"5.."`):
			return v(0.2)
		case strings.Contains(q, `status=~"4.."`):
			return v(1)
		case strings.Contains(q, `le=~"^(?:0\\.5)$"`):
			return v(8) // satisfied
		case strings.Contains(q, `le=~"^(?:2\\.5)$"`):
			return v(9) // within 4T
		}
		return v(10) // requests and the histogram count
	}}
	rep, err := newAPMService(prom).APMServices(context.Background(), "t1", "cs-1", "", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Services) != 2 {
		t.Fatalf("want shop and blog (the worker has no web traffic), got %+v", rep.Services)
	}
	shop := rep.Services[0]
	if shop.AppName != "shop" || !shop.HasTraffic || shop.Environment != "vcluster-dev" {
		t.Fatalf("shop row: %+v", shop)
	}
	if *shop.RequestsPerSec != 10 || *shop.LatencyP95Ms != 180 || math.Abs(*shop.Error5xxPct-2) > 1e-9 || math.Abs(*shop.Error4xxPct-10) > 1e-9 {
		t.Fatalf("shop figures: %+v", shop.APMFigures)
	}
	if math.Abs(*shop.Apdex-0.85) > 1e-9 { // (8 + 1/2) / 10
		t.Fatalf("apdex = %v", *shop.Apdex)
	}
	if *shop.Previous.RequestsPerSec != 5 {
		t.Fatalf("previous period: %+v", shop.Previous)
	}
	blog := rep.Services[1]
	if blog.AppName != "blog" || blog.HasTraffic || blog.RequestsPerSec != nil {
		t.Fatalf("blog has no traffic: %+v", blog)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `exported_namespace=~"^(?:vcluster-dev|vcluster-prod)$"`) || !strings.Contains(q, "label_replace(") {
			t.Errorf("query not pinned or not grouped by app: %s", q)
		}
	}
}

func TestAPMAppRoutesAndStatusClasses(t *testing.T) {
	prom := &seriesFake{answer: func(q string, _ time.Time) []ports.VectorSample {
		route := func(path string, x float64) ports.VectorSample {
			return ports.VectorSample{Labels: map[string]string{"path": path, "method": "GET"}, Value: x}
		}
		switch {
		case strings.Contains(q, "sum by (status)"):
			return []ports.VectorSample{
				{Labels: map[string]string{"status": "200"}, Value: 900},
				{Labels: map[string]string{"status": "201"}, Value: 50},
				{Labels: map[string]string{"status": "503"}, Value: 10},
			}
		case strings.Contains(q, "sum by (path, method, le)"):
			return []ports.VectorSample{route("/api", 250), route("/", 40)}
		case strings.Contains(q, "sum by (path, method)") && strings.Contains(q, `status=~"5.."`):
			return []ports.VectorSample{route("/api", 0.5)}
		case strings.Contains(q, "sum by (path, method)"):
			return []ports.VectorSample{route("/api", 5), route("/", 20)}
		}
		return one(1)
	}}
	rep, err := newAPMService(prom).APMApp(context.Background(), "t1", "cs-1", "app-1", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Routes) != 2 || rep.Routes[0].Path != "/" || rep.Routes[1].Path != "/api" {
		t.Fatalf("routes busiest first: %+v", rep.Routes)
	}
	if math.Abs(*rep.Routes[1].Error5xxPct-10) > 1e-9 || *rep.Routes[1].LatencyP95Ms != 250 || *rep.Routes[0].Error5xxPct != 0 {
		t.Fatalf("route figures: %+v", rep.Routes)
	}
	if rep.StatusClasses["2xx"] != 950 || rep.StatusClasses["5xx"] != 10 {
		t.Fatalf("status classes: %v", rep.StatusClasses)
	}
	if rep.RoutesNote == "" || rep.Timeline == nil {
		t.Fatal("note and timeline expected")
	}
	if _, err := newAPMService(prom).APMApp(context.Background(), "t2", "cs-1", "app-1", "24h"); err != ErrUnknownApp {
		t.Fatalf("another tenant's app: %v", err)
	}
}
