package gcp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// skuJSON has the shape of a Cloud Billing Catalog SKU, cut down.
func skuJSON(desc, usage, unit string, nanos int64, regions ...string) string {
	return fmt.Sprintf(`{"description":%q,"category":{"resourceFamily":"Compute","usageType":%q},
	 "serviceRegions":["%s"],"pricingInfo":[{"pricingExpression":{"usageUnit":%q,
	 "tieredRates":[{"unitPrice":{"units":"0","nanos":%d}}]}}]}`, desc, usage, strings.Join(regions, `","`), unit, nanos)
}

func catalog(t *testing.T, fail *atomic.Bool) *List {
	pages := []string{
		`{"skus":[` + strings.Join([]string{
			skuJSON("N2 Instance Core running in Belgium", "OnDemand", "h", 31611799, "europe-west1"),
			skuJSON("N2 Instance Ram running in Belgium", "OnDemand", "GiBy.h", 4237100, "europe-west1"),
			skuJSON("Commitment v1: N2 Cpu in Belgium for 1 Year", "Commit1Yr", "h", 19915000, "europe-west1"),
		}, ",") + `],"nextPageToken":"p2"}`,
		`{"skus":[` + strings.Join([]string{
			skuJSON("Spot Preemptible N2 Instance Core running in Belgium", "Preemptible", "h", 7650000, "europe-west1"),
			skuJSON("Spot Preemptible N2 Instance Ram running in Belgium", "Preemptible", "GiBy.h", 1025000, "europe-west1"),
			skuJSON("N2D AMD Instance Core running in Belgium", "OnDemand", "h", 27502000, "europe-west1"),
			skuJSON("N2D AMD Instance Ram running in Belgium", "OnDemand", "GiBy.h", 3686000, "europe-west1"),
		}, ",") + `],"nextPageToken":""}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail != nil && fail.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("pageToken") == "p2" {
			fmt.Fprint(w, pages[1])
			return
		}
		fmt.Fprint(w, pages[0])
	}))
	t.Cleanup(srv.Close)
	return &List{catalog: srv.URL, now: time.Now, client: func(context.Context) (*http.Client, error) { return srv.Client(), nil }}
}

// price waits for the background load, then asks again.
func price(t *testing.T, l *List, m entity.Machine) (port.Price, error) {
	t.Helper()
	_, _ = l.HourlyPrice(context.Background(), m)
	l.Wait()
	return l.HourlyPrice(context.Background(), m)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestStandardMachine(t *testing.T) {
	l := catalog(t, nil)
	got, err := price(t, l, entity.Machine{Region: "europe-west1", InstanceType: "n2-standard-4"})
	want := 4*0.031611799 + 16*0.0042371
	if err != nil || !near(got.USDPerHour, want) || got.Source != "gcp billing catalog" {
		t.Fatalf("got %+v, %v; want %v", got, err, want)
	}
	got, err = l.HourlyPrice(context.Background(), entity.Machine{Region: "europe-west1", InstanceType: "n2-highmem-2", Spot: true})
	want = 2*0.00765 + 16*0.001025
	if err != nil || !near(got.USDPerHour, want) || got.Source != "gcp spot prices" {
		t.Fatalf("spot got %+v, %v; want %v", got, err, want)
	}
	got, err = l.HourlyPrice(context.Background(), entity.Machine{Region: "europe-west1", InstanceType: "n2d-custom-4-8192"})
	want = 4*0.027502 + 8*0.003686
	if err != nil || !near(got.USDPerHour, want) {
		t.Fatalf("custom got %+v, %v; want %v", got, err, want)
	}
}

func TestNoPrice(t *testing.T) {
	l := catalog(t, nil)
	for _, m := range []entity.Machine{
		{Region: "asia-east1", InstanceType: "n2-standard-4"}, // no SKU in that region
		{Region: "europe-west1", InstanceType: "e2-medium"},   // shared core
		{Region: "europe-west1", InstanceType: "z9-standard-4"},
		{Region: "europe-west1", InstanceType: "n2-weird-4"}, // no capacity to fall back on
	} {
		if _, err := price(t, l, m); !errors.Is(err, port.ErrNoPrice) {
			t.Errorf("%s in %s: err %v", m.InstanceType, m.Region, err)
		}
	}
}

func TestSize(t *testing.T) {
	cases := []struct {
		m        entity.Machine
		cpu, gib float64
		family   string
	}{
		{entity.Machine{InstanceType: "n1-standard-2"}, 2, 7.5, "n1"},
		{entity.Machine{InstanceType: "n1-highcpu-8"}, 8, 7.2, "n1"},
		{entity.Machine{InstanceType: "custom-4-16384"}, 4, 16, "n1"},
		{entity.Machine{InstanceType: "e2-highmem-4"}, 4, 32, "e2"},
		{entity.Machine{InstanceType: "c3-standard-4-lssd", CPUMillis: 4000, MemoryBytes: 16 << 30}, 4, 16, "c3"},
	}
	for _, c := range cases {
		f, cpu, gib, err := size(c.m)
		if err != nil || f != c.family || !near(cpu, c.cpu) || !near(gib, c.gib) {
			t.Errorf("%s: %s %v %v %v", c.m.InstanceType, f, cpu, gib, err)
		}
	}
}

func TestStillLoadingThenFailedRefreshKeepsTheCatalog(t *testing.T) {
	var fail atomic.Bool
	l := catalog(t, &fail)
	m := entity.Machine{Region: "europe-west1", InstanceType: "n2-standard-4"}
	if _, err := l.HourlyPrice(context.Background(), m); err == nil {
		t.Fatal("want still loading")
	}
	l.Wait()
	if _, err := l.HourlyPrice(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	// A day later the refresh fails: the old catalog still answers.
	fail.Store(true)
	day := time.Now().Add(25 * time.Hour)
	l.now = func() time.Time { return day }
	if _, err := l.HourlyPrice(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	l.Wait()
	if got, err := l.HourlyPrice(context.Background(), m); err != nil || got.USDPerHour <= 0 {
		t.Fatalf("after a failed refresh: %+v, %v", got, err)
	}
}

func TestFirstLoadFails(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	l := catalog(t, &fail)
	m := entity.Machine{Region: "europe-west1", InstanceType: "n2-standard-4"}
	if _, err := price(t, l, m); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("err %v", err)
	}
}

// onePage is a catalog of these SKUs only.
func onePage(t *testing.T, skus ...string) *List {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"skus":[`+strings.Join(skus, ",")+`],"nextPageToken":""}`)
	}))
	t.Cleanup(srv.Close)
	return &List{catalog: srv.URL, now: time.Now, client: func(context.Context) (*http.Client, error) { return srv.Client(), nil }}
}

func TestGPUsArePricedApart(t *testing.T) {
	l := onePage(t,
		skuJSON("G2 Instance Core running in Belgium", "OnDemand", "h", 24000000, "europe-west1"),
		skuJSON("G2 Instance Ram running in Belgium", "OnDemand", "GiBy.h", 2800000, "europe-west1"),
		skuJSON("Nvidia L4 GPU running in Belgium", "OnDemand", "h", 560000000, "europe-west1"),
		skuJSON("Nvidia L4 GPU attached to Spot Preemptible VMs running in Belgium", "Preemptible", "h", 220000000, "europe-west1"),
		skuJSON("G2 Instance Core running in Belgium", "Preemptible", "h", 9000000, "europe-west1"),
		skuJSON("G2 Instance Ram running in Belgium", "Preemptible", "GiBy.h", 1000000, "europe-west1"),
		skuJSON("N1 Predefined Instance Core running in Belgium", "OnDemand", "h", 31000000, "europe-west1"),
		skuJSON("N1 Predefined Instance Ram running in Belgium", "OnDemand", "GiBy.h", 4000000, "europe-west1"),
		skuJSON("Nvidia Tesla T4 GPU running in Belgium", "OnDemand", "h", 350000000, "europe-west1"),
		// Not what a node pays: a licensed workstation, a commitment.
		skuJSON("Nvidia Tesla T4 Virtual Workstation GPU running in Belgium", "OnDemand", "h", 900000000, "europe-west1"),
		skuJSON("Commitment v1: Nvidia Tesla T4 GPU running in Belgium", "Commit1Yr", "h", 100000000, "europe-west1"),
	)
	// g2-standard-4: 4 vCPUs, 16 GiB, one L4 (GKE names it nvidia-l4).
	got, err := price(t, l, entity.Machine{Region: "europe-west1", InstanceType: "g2-standard-4", GPUs: 1, GPUModel: "nvidia-l4"})
	if want := 4*0.024 + 16*0.0028 + 0.56; err != nil || !near(got.USDPerHour, want) {
		t.Fatalf("g2 got %+v, %v; want %v", got, err, want)
	}
	got, err = l.HourlyPrice(context.Background(), entity.Machine{Region: "europe-west1", InstanceType: "g2-standard-4", GPUs: 1, GPUModel: "nvidia-l4", Spot: true})
	if want := 4*0.009 + 16*0.001 + 0.22; err != nil || !near(got.USDPerHour, want) {
		t.Fatalf("spot g2 got %+v, %v; want %v", got, err, want)
	}
	// Two T4s on an N1, named the way GPU feature discovery names them.
	got, err = l.HourlyPrice(context.Background(), entity.Machine{Region: "europe-west1", InstanceType: "n1-standard-4", GPUs: 2, GPUModel: "T4"})
	if want := 4*0.031 + 15*0.004 + 2*0.35; err != nil || !near(got.USDPerHour, want) {
		t.Fatalf("n1 with T4s got %+v, %v; want %v", got, err, want)
	}
	// A GPU without its price, or without a name, leaves the node unpriced
	// rather than priced as if it had none.
	for _, m := range []entity.Machine{
		{Region: "europe-west1", InstanceType: "n1-standard-4", GPUs: 1, GPUModel: "nvidia-tesla-v100"},
		{Region: "europe-west1", InstanceType: "n1-standard-4", GPUs: 1},
	} {
		if _, err := l.HourlyPrice(context.Background(), m); !errors.Is(err, port.ErrNoPrice) {
			t.Errorf("%+v: err %v", m, err)
		}
	}
}

func TestGPUNames(t *testing.T) {
	for in, want := range map[string]string{
		"nvidia-tesla-t4": "t4", "Nvidia Tesla T4": "t4", "T4": "t4", "nvidia-l4": "l4",
		"nvidia-a100-80gb": "a100-80gb", "Nvidia A100 80GB": "a100-80gb", "nvidia-h100-80gb": "h100-80gb",
	} {
		if got := gpuName(in); got != want {
			t.Errorf("gpuName(%q) = %q, want %q", in, got, want)
		}
	}
}
