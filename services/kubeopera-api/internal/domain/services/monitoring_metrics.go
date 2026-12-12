package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

var (
	ErrUnknownEnvironment = errors.New("unknown environment for this cloudspace")
	ErrUnknownApp         = errors.New("unknown app for this cloudspace")
)

// Series keys in MonitoringMetricsReport.Series.
const (
	SeriesLatencyP50  = "latency_p50_ms"
	SeriesLatencyP95  = "latency_p95_ms"
	SeriesLatencyP99  = "latency_p99_ms"
	SeriesRequests    = "requests_per_sec"
	SeriesErrors5xx   = "error_5xx_pct"
	SeriesErrors4xx   = "error_4xx_pct"
	SeriesNetworkRx   = "network_rx_bytes_per_sec"
	SeriesNetworkTx   = "network_tx_bytes_per_sec"
	metricsUnavailMsg = "Request metrics aren't available right now. Try again in a few minutes."
)

type metricsRange struct {
	span, step, window time.Duration
}

// Ranges a tenant can ask for. The rate window is at least 5 minutes so a 60 s
// scrape interval always has enough samples.
var metricsRanges = map[string]metricsRange{
	"1h":  {time.Hour, time.Minute, 5 * time.Minute},
	"6h":  {6 * time.Hour, 5 * time.Minute, 5 * time.Minute},
	"24h": {24 * time.Hour, 15 * time.Minute, 15 * time.Minute},
	"7d":  {7 * 24 * time.Hour, time.Hour, time.Hour},
}

// MonitoringScope says what the report covers.
type MonitoringScope struct {
	Environment string `json:"environment,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	AppName     string `json:"app_name,omitempty"`
}

// MonitoringMetricsReport is request latency, traffic, errors and network over
// time on one shared timeline. A null value is a step with no data, which stays
// a gap (for example during the nightly stop), never a zero.
type MonitoringMetricsReport struct {
	Range      string                `json:"range"`
	StepSecs   int                   `json:"step_secs"`
	From       time.Time             `json:"from"`
	To         time.Time             `json:"to"`
	Scope      MonitoringScope       `json:"scope"`
	Available  bool                  `json:"available"`
	Reason     string                `json:"reason,omitempty"`
	Timestamps []int64               `json:"timestamps"`
	Series     map[string][]*float64 `json:"series"`
}

// MonitoringMetricsService builds named Prometheus queries for a tenant's own
// environments. The namespace is always pinned from the cloudspace's vClusters,
// and anything the caller passes is checked against them first.
type MonitoringMetricsService struct {
	prom ports.MetricsQuerier
	pods ports.HostPodLister
	apps ports.AppRepository
	now  func() time.Time
	// For the APM views (WithAPM); nil leaves them off.
	series  ports.MetricsSeriesQuerier
	deploys ports.DeployEventRepository
}

func NewMonitoringMetricsService(prom ports.MetricsQuerier, pods ports.HostPodLister, apps ports.AppRepository) *MonitoringMetricsService {
	return &MonitoringMetricsService{prom: prom, pods: pods, apps: apps, now: time.Now}
}

// metricsSelectors are the label matchers for ingress-nginx and cAdvisor.
type metricsSelectors struct {
	ingress string
	network string
	pods    string
}

// Metrics reports a cloudspace (or one environment, or one app) over rangeKey.
// The caller must already have checked that the cloudspace is theirs.
func (s *MonitoringMetricsService) Metrics(ctx context.Context, tenantID, cloudSpaceID, environment, appID, rangeKey string) (*MonitoringMetricsReport, error) {
	if rangeKey == "" {
		rangeKey = "24h"
	}
	rg, ok := metricsRanges[rangeKey]
	if !ok {
		return nil, ErrInvalidRange
	}
	scope, sel, err := s.resolve(ctx, tenantID, cloudSpaceID, environment, appID)
	if err != nil {
		return nil, err
	}

	end := s.now().UTC().Truncate(rg.step)
	start := end.Add(-rg.span)
	rep := &MonitoringMetricsReport{
		Range: rangeKey, StepSecs: int(rg.step / time.Second), From: start, To: end,
		Scope: scope, Available: true, Series: map[string][]*float64{},
	}
	for t := start; !t.After(end); t = t.Add(rg.step) {
		rep.Timestamps = append(rep.Timestamps, t.Unix())
	}
	if sel == nil {
		// The cloudspace has no ready environment yet: nothing to measure.
		for key := range buildMetricQueries(metricsSelectors{}, rg.window) {
			rep.Series[key] = make([]*float64, len(rep.Timestamps))
		}
		return rep, nil
	}

	queries := buildMetricQueries(*sel, rg.window)
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed int
	)
	for key, q := range queries {
		wg.Add(1)
		go func(key, q string) {
			defer wg.Done()
			values, err := s.prom.QueryRange(ctx, q, start, end, rg.step)
			points := make([]*float64, len(rep.Timestamps))
			if err == nil {
				for i, ts := range rep.Timestamps {
					if v, ok := values[ts]; ok {
						v := v
						points[i] = &v
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
			}
			rep.Series[key] = points
		}(key, q)
	}
	wg.Wait()
	if failed > 0 {
		rep.Available = false
		rep.Reason = metricsUnavailMsg
	}
	return rep, nil
}

// resolve checks environment and app against the cloudspace and returns the
// label matchers. A nil selector means there is nothing to query yet.
func (s *MonitoringMetricsService) resolve(ctx context.Context, tenantID, cloudSpaceID, environment, appID string) (MonitoringScope, *metricsSelectors, error) {
	t, err := resolveMonitoringTarget(ctx, s.pods, s.apps, tenantID, cloudSpaceID, environment, appID)
	if err != nil || len(t.namespaces) == 0 {
		return t.scope, nil, err
	}
	sel := selectorsFor(t.namespaces, t.virtualNS)
	return t.scope, &sel, nil
}

// monitoringTarget is what a tenant may read: host namespaces (none when no
// environment is ready yet) and, for one app, its namespace in its vCluster.
type monitoringTarget struct {
	scope      MonitoringScope
	namespaces []string
	virtualNS  string
}

// resolveMonitoringTarget checks environment and app against the cloudspace.
func resolveMonitoringTarget(ctx context.Context, pods ports.HostPodLister, apps ports.AppRepository, tenantID, cloudSpaceID, environment, appID string) (monitoringTarget, error) {
	t := monitoringTarget{scope: MonitoringScope{Environment: environment, AppID: appID}}
	vcs, err := pods.VClusterNamespaces(ctx, cloudSpaceID)
	if err != nil {
		return t, fmt.Errorf("list environments: %w", err)
	}
	namespaces := make([]string, 0, len(vcs))
	byCR := map[string]string{}
	for _, vc := range vcs {
		namespaces = append(namespaces, vc.HostNamespace)
		byCR[vc.CRName] = vc.HostNamespace
	}
	if environment != "" {
		if !containsString(namespaces, environment) {
			return t, ErrUnknownEnvironment
		}
		namespaces = []string{environment}
	}
	if appID != "" {
		app, err := apps.FindByID(ctx, appID, tenantID)
		if err != nil || app == nil || app.CloudSpaceID != cloudSpaceID || app.Namespace == "" {
			return t, ErrUnknownApp
		}
		t.scope.AppName = app.Name
		t.virtualNS = app.Namespace
		// Narrow to the app's own environment when it is pinned to one.
		if host, ok := byCR[app.TenantCRName]; ok && app.TenantCRName != "" {
			if environment != "" && environment != host {
				return t, ErrUnknownApp
			}
			namespaces = []string{host}
			t.scope.Environment = host
		}
	}
	t.namespaces = namespaces
	return t, nil
}

// selectorsFor pins host namespaces, and with virtualNS set, the synced objects
// of that one app. vcluster names synced objects <name>-x-<namespace>-x-<vcluster>,
// and every app has a namespace of its own inside its vCluster.
func selectorsFor(hostNamespaces []string, virtualNS string) metricsSelectors {
	ns := anchoredRegex(hostNamespaces)
	sel := metricsSelectors{
		ingress: "exported_namespace=~" + ns,
		network: `namespace=~` + ns + `,interface="eth0"`,
		pods:    "namespace=~" + ns,
	}
	if virtualNS != "" {
		synced := strconv.Quote(".+-x-" + regexp.QuoteMeta(virtualNS) + "-x-.+")
		sel.ingress += ",ingress=~" + synced
		sel.network += ",pod=~" + synced
		sel.pods += ",pod=~" + synced
	}
	return sel
}

// anchoredRegex is a PromQL string literal matching exactly one of values.
func anchoredRegex(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = regexp.QuoteMeta(v)
	}
	return strconv.Quote("^(?:" + strings.Join(quoted, "|") + ")$")
}

func buildMetricQueries(sel metricsSelectors, window time.Duration) map[string]string {
	w := "[" + strconv.Itoa(int(window/time.Second)) + "s]"
	reqs := func(extra string) string {
		return "sum(rate(nginx_ingress_controller_requests{" + sel.ingress + extra + "}" + w + "))"
	}
	quantile := func(q string) string {
		return "1000 * histogram_quantile(" + q + ", sum by (le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{" +
			sel.ingress + "}" + w + ")))"
	}
	// "or vector(0)" keeps 0% when there were requests but no errors; with no
	// requests at all the division has nothing to divide by and stays a gap.
	errPct := func(class string) string {
		return "100 * (" + reqs(`,status=~"`+class+`"`) + " or vector(0)) / " + reqs("")
	}
	net := func(metric string) string {
		return "sum(rate(" + metric + "{" + sel.network + "}" + w + "))"
	}
	return map[string]string{
		SeriesLatencyP50: quantile("0.5"),
		SeriesLatencyP95: quantile("0.95"),
		SeriesLatencyP99: quantile("0.99"),
		SeriesRequests:   reqs(""),
		SeriesErrors5xx:  errPct("5.."),
		SeriesErrors4xx:  errPct("4.."),
		SeriesNetworkRx:  net("container_network_receive_bytes_total"),
		SeriesNetworkTx:  net("container_network_transmit_bytes_total"),
	}
}

func containsString(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}
