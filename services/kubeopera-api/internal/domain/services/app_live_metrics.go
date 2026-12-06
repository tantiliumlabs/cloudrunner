package services

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// The app Metrics tab shows the last half hour at one-minute steps. Rates use
// a 5-minute window so a 60 s scrape interval always has enough samples.
const (
	liveSpan   = 30 * time.Minute
	liveStep   = time.Minute
	liveWindow = 5 * time.Minute
)

// Query keys for AppLiveMetrics.
const (
	liveCPUCores   = "cpu_cores"
	liveCPURequest = "cpu_request"
	liveCPULimit   = "cpu_limit"
	liveMemBytes   = "mem_bytes"
	liveMemRequest = "mem_request"
	liveMemLimit   = "mem_limit"
	liveRequests   = "requests"
	liveErrors     = "errors_5xx_pct"
	liveP50        = "p50"
	liveP90        = "p90"
	liveP95        = "p95"
	liveP99        = "p99"
)

const mib = 1024 * 1024

// AppLiveMetrics reports one app's CPU, memory, requests, errors and latency
// over the last half hour from Prometheus (cAdvisor, kube-state-metrics and
// ingress-nginx). The caller must already have checked that the app is the
// tenant's.
func (s *MonitoringMetricsService) AppLiveMetrics(ctx context.Context, app *models.App) (*models.Metrics, error) {
	podSel, ingressSel, err := s.appSelectors(ctx, app)
	if err != nil {
		return nil, err
	}

	end := s.now().UTC().Truncate(liveStep)
	start := end.Add(-liveSpan)
	out := &models.Metrics{Timestamp: end, Available: true, StepSecs: int(liveStep / time.Second)}
	for t := start; !t.After(end); t = t.Add(liveStep) {
		out.Timestamps = append(out.Timestamps, t.Unix())
	}

	queries := buildLiveQueries(podSel, ingressSel, liveWindow)
	series := make(map[string][]*float64, len(queries))
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed bool
	)
	for key, q := range queries {
		wg.Add(1)
		go func(key, q string) {
			defer wg.Done()
			values, err := s.prom.QueryRange(ctx, q, start, end, liveStep)
			points := make([]*float64, len(out.Timestamps))
			for i, ts := range out.Timestamps {
				if v, ok := values[ts]; ok && err == nil {
					v := v
					points[i] = &v
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = true
			}
			series[key] = points
		}(key, q)
	}
	wg.Wait()
	if failed {
		out.Available = false
		out.Reason = "Some metrics aren't available right now. Try again in a few minutes."
	}

	// CPU as a percentage of the CPU request, like the HPA target. Without
	// a request it is a percentage of one core.
	cpuReq := last(series[liveCPURequest])
	divisor := cpuReq
	if divisor <= 0 {
		divisor = 1
	}
	out.CPU = summarize(scale(series[liveCPUCores], 100/divisor))
	out.CPU.Request, out.CPU.Limit = cpuReq, last(series[liveCPULimit])

	out.Memory = summarize(scale(series[liveMemBytes], 1.0/mib))
	out.Memory.Request = last(series[liveMemRequest]) / mib
	out.Memory.Limit = last(series[liveMemLimit]) / mib

	out.Requests.History = series[liveRequests]
	out.Requests.Rate = last(series[liveRequests])
	out.Errors.History = series[liveErrors]
	out.Errors.Rate = last(series[liveErrors])
	out.Latency = models.LatencyMetrics{
		P50: roundMs(last(series[liveP50])), P90: roundMs(last(series[liveP90])),
		P95: roundMs(last(series[liveP95])), P99: roundMs(last(series[liveP99])),
		History: series[liveP95],
	}
	return out, nil
}

// appSelectors pins the app's pods and ingresses. Apps in a vCluster run as
// synced objects named <name>-x-<namespace>-x-<vcluster> in the vCluster's
// host namespace; others run in their own namespace on the host.
func (s *MonitoringMetricsService) appSelectors(ctx context.Context, app *models.App) (podSel, ingressSel string, err error) {
	if app.CloudSpaceID != "" {
		vcs, err := s.pods.VClusterNamespaces(ctx, app.CloudSpaceID)
		if err != nil {
			return "", "", err
		}
		var hosts []string
		for _, vc := range vcs {
			if app.TenantCRName == "" || vc.CRName == app.TenantCRName {
				hosts = append(hosts, vc.HostNamespace)
			}
		}
		if len(hosts) > 0 {
			ns := anchoredRegex(hosts)
			synced := strconv.Quote(".+-x-" + regexp.QuoteMeta(app.Namespace) + "-x-.+")
			return "namespace=~" + ns + ",pod=~" + synced, "exported_namespace=~" + ns + ",ingress=~" + synced, nil
		}
	}
	ns := strconv.Quote(app.Namespace)
	return "namespace=" + ns, "exported_namespace=" + ns, nil
}

func buildLiveQueries(podSel, ingressSel string, window time.Duration) map[string]string {
	w := "[" + strconv.Itoa(int(window/time.Second)) + "s]"
	reqs := func(extra string) string {
		return "sum(rate(nginx_ingress_controller_requests{" + ingressSel + extra + "}" + w + "))"
	}
	quantile := func(q string) string {
		return "1000 * histogram_quantile(" + q + ", sum by (le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{" +
			ingressSel + "}" + w + ")))"
	}
	resource := func(metric, res string) string {
		return "sum(" + metric + `{` + podSel + `,resource="` + res + `"})`
	}
	return map[string]string{
		liveCPUCores:   "sum(rate(container_cpu_usage_seconds_total{" + podSel + `,container!=""}` + w + "))",
		liveCPURequest: resource("kube_pod_container_resource_requests", "cpu"),
		liveCPULimit:   resource("kube_pod_container_resource_limits", "cpu"),
		liveMemBytes:   "sum(container_memory_working_set_bytes{" + podSel + `,container!=""})`,
		liveMemRequest: resource("kube_pod_container_resource_requests", "memory"),
		liveMemLimit:   resource("kube_pod_container_resource_limits", "memory"),
		liveRequests:   reqs(""),
		// "or vector(0)": requests but no errors is 0 %; no requests at all
		// stays a gap.
		liveErrors: "100 * (" + reqs(`,status=~"5.."`) + " or vector(0)) / " + reqs(""),
		liveP50:    quantile("0.5"),
		liveP90:    quantile("0.9"),
		liveP95:    quantile("0.95"),
		liveP99:    quantile("0.99"),
	}
}

// last is the most recent non-gap point, or 0.
func last(points []*float64) float64 {
	for i := len(points) - 1; i >= 0; i-- {
		if points[i] != nil {
			return *points[i]
		}
	}
	return 0
}

func scale(points []*float64, factor float64) []*float64 {
	out := make([]*float64, len(points))
	for i, p := range points {
		if p != nil {
			v := *p * factor
			out[i] = &v
		}
	}
	return out
}

func summarize(points []*float64) models.MetricData {
	d := models.MetricData{History: points, Current: last(points)}
	n := 0
	for _, p := range points {
		if p == nil {
			continue
		}
		d.Average += *p
		d.Max = math.Max(d.Max, *p)
		n++
	}
	if n > 0 {
		d.Average /= float64(n)
	}
	return d
}

func roundMs(v float64) int { return int(math.Round(v)) }
