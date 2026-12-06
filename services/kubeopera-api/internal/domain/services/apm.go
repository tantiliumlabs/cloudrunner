package services

import (
	"context"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// apdexThresholdMs is Apdex's T: requests within T satisfy, within 4T (the
// next bucket at or above it) are tolerated, slower ones frustrate.
const apdexThresholdMs = 500

// maxAPMRoutes caps the routes table.
const maxAPMRoutes = 50

// APMPrevious is the same figures over the period before.
type APMPrevious struct {
	RequestsPerSec *float64 `json:"requests_per_sec"`
	LatencyP95Ms   *float64 `json:"latency_p95_ms"`
	Error5xxPct    *float64 `json:"error_5xx_pct"`
}

// APMFigures are request figures over a period.
type APMFigures struct {
	RequestsPerSec *float64 `json:"requests_per_sec"`
	LatencyP50Ms   *float64 `json:"latency_p50_ms"`
	LatencyP95Ms   *float64 `json:"latency_p95_ms"`
	LatencyP99Ms   *float64 `json:"latency_p99_ms"`
	Error5xxPct    *float64 `json:"error_5xx_pct"`
	Error4xxPct    *float64 `json:"error_4xx_pct"`
	// Apdex is 0..1: (satisfied + tolerating/2) / all requests.
	Apdex    *float64    `json:"apdex"`
	Previous APMPrevious `json:"previous"`
}

// APMService is one app's row in the services table.
type APMService struct {
	AppID       string `json:"app_id"`
	AppName     string `json:"app_name"`
	Environment string `json:"environment,omitempty"`
	HasTraffic  bool   `json:"has_traffic"`
	APMFigures
	// Spark is requests per second on the report's timeline.
	Spark []*float64 `json:"spark"`
}

// APMServicesReport lists a cloudspace's web apps with their request figures.
type APMServicesReport struct {
	Range          string       `json:"range"`
	StepSecs       int          `json:"step_secs"`
	From           time.Time    `json:"from"`
	To             time.Time    `json:"to"`
	Timestamps     []int64      `json:"timestamps"`
	ApdexThreshold int          `json:"apdex_threshold_ms"`
	Services       []APMService `json:"services"`
	Available      bool         `json:"available"`
	Reason         string       `json:"reason,omitempty"`
}

// APMRoute is one ingress rule path. Ingress-nginx counts requests by the
// rule that matched, not by URL; per-URL figures need traces.
type APMRoute struct {
	Path           string   `json:"path"`
	Method         string   `json:"method"`
	RequestsPerSec float64  `json:"requests_per_sec"`
	LatencyP95Ms   *float64 `json:"latency_p95_ms"`
	Error5xxPct    *float64 `json:"error_5xx_pct"`
}

// APMDeploy marks a release on the charts.
type APMDeploy struct {
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	Version    string    `json:"version,omitempty"`
	ActorEmail string    `json:"actor_email,omitempty"`
}

// APMAppReport is one app's request figures, over time and by route.
type APMAppReport struct {
	AppID          string                   `json:"app_id"`
	AppName        string                   `json:"app_name"`
	Summary        APMFigures               `json:"summary"`
	Timeline       *MonitoringMetricsReport `json:"timeline"`
	Routes         []APMRoute               `json:"routes"`
	RoutesNote     string                   `json:"routes_note"`
	StatusClasses  map[string]float64       `json:"status_classes"`
	Deploys        []APMDeploy              `json:"deploys"`
	ApdexThreshold int                      `json:"apdex_threshold_ms"`
	Available      bool                     `json:"available"`
	Reason         string                   `json:"reason,omitempty"`
}

const apmRoutesNote = "Routes are the paths in the app's address rules. Figures for each URL need tracing."

// WithAPM adds what the APM views need: every series of a query, and deploys.
func (s *MonitoringMetricsService) WithAPM(series ports.MetricsSeriesQuerier, deploys ports.DeployEventRepository) *MonitoringMetricsService {
	s.series, s.deploys = series, deploys
	return s
}

// APMEnabled reports whether the APM views can be served.
func (s *MonitoringMetricsService) APMEnabled() bool { return s.series != nil }

// syncedVNS turns a synced ingress name (<name>-x-<namespace>-x-<vcluster>)
// into the app's virtual namespace, so several ingresses of one app add up.
func syncedVNS(expr string) string {
	return `label_replace(` + expr + `, "vns", "$1", "ingress", "^.+-x-(.+)-x-.+$")`
}

// apmQueries are the per-app instant queries over window w (a PromQL range).
func apmQueries(sel string, w string) map[string]string {
	by := "exported_namespace, vns"
	rate := func(metric, extra, offset string) string {
		return syncedVNS("rate(" + metric + "{" + sel + extra + "}" + w + offset + ")")
	}
	sum := func(metric, extra, offset string) string {
		return "sum by (" + by + ") (" + rate(metric, extra, offset) + ")"
	}
	quantile := func(q, offset string) string {
		return "1000 * histogram_quantile(" + q + ", sum by (" + by + ", le) (" +
			rate("nginx_ingress_controller_request_duration_seconds_bucket", "", offset) + "))"
	}
	const req = "nginx_ingress_controller_requests"
	const bucket = "nginx_ingress_controller_request_duration_seconds_bucket"
	const count = "nginx_ingress_controller_request_duration_seconds_count"
	tolerated := SnapLatencyThreshold(4 * apdexThresholdMs)
	return map[string]string{
		"rps":       sum(req, "", ""),
		"bad5":      sum(req, `,status=~"5.."`, ""),
		"bad4":      sum(req, `,status=~"4.."`, ""),
		"p50":       quantile("0.5", ""),
		"p95":       quantile("0.95", ""),
		"p99":       quantile("0.99", ""),
		"satisfied": sum(bucket, ","+leMatcher(apdexThresholdMs), ""),
		"tolerated": sum(bucket, ","+leMatcher(tolerated), ""),
		"count":     sum(count, "", ""),
		"prev_rps":  sum(req, "", " offset "+w[1:len(w)-1]),
		"prev_bad5": sum(req, `,status=~"5.."`, " offset "+w[1:len(w)-1]),
		"prev_p95":  quantile("0.95", " offset "+w[1:len(w)-1]),
	}
}

// figuresFrom assembles one app's figures from the query results.
func figuresFrom(v map[string]*float64) (APMFigures, bool) {
	f := APMFigures{
		RequestsPerSec: v["rps"], LatencyP50Ms: v["p50"], LatencyP95Ms: v["p95"], LatencyP99Ms: v["p99"],
		Previous: APMPrevious{RequestsPerSec: v["prev_rps"], LatencyP95Ms: v["prev_p95"]},
	}
	pct := func(bad, all *float64) *float64 {
		if all == nil || *all <= 0 {
			return nil
		}
		p := 0.0
		if bad != nil {
			p = 100 * *bad / *all
		}
		return &p
	}
	f.Error5xxPct = pct(v["bad5"], v["rps"])
	f.Error4xxPct = pct(v["bad4"], v["rps"])
	f.Previous.Error5xxPct = pct(v["prev_bad5"], v["prev_rps"])
	if c := v["count"]; c != nil && *c > 0 {
		sat, tol := 0.0, 0.0
		if v["satisfied"] != nil {
			sat = *v["satisfied"]
		}
		if v["tolerated"] != nil {
			tol = math.Max(0, *v["tolerated"]-sat)
		}
		a := math.Max(0, math.Min(1, (sat+tol/2) / *c))
		f.Apdex = &a
	}
	return f, f.RequestsPerSec != nil && *f.RequestsPerSec > 0
}

type apmKey struct{ host, vns string }

// runVectors runs instant queries concurrently, keyed by query name then by
// labels picked with key. A failure in any query is reported.
func (s *MonitoringMetricsService) runVectors(ctx context.Context, queries map[string]string, at time.Time, key func(map[string]string) string) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
	)
	for name, q := range queries {
		wg.Add(1)
		go func(name, q string) {
			defer wg.Done()
			res, err := s.series.QueryVector(ctx, q, at)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			m := map[string]float64{}
			for _, r := range res {
				m[key(r.Labels)] = r.Value
			}
			out[name] = m
		}(name, q)
	}
	wg.Wait()
	return out, firstErr
}

// APMServices lists every web app in the cloudspace (or one environment)
// with its request figures over rangeKey, compared with the period before.
func (s *MonitoringMetricsService) APMServices(ctx context.Context, tenantID, cloudSpaceID, environment, rangeKey string) (*APMServicesReport, error) {
	if rangeKey == "" {
		rangeKey = "24h"
	}
	rg, ok := metricsRanges[rangeKey]
	if !ok {
		return nil, ErrInvalidRange
	}
	_, sel, err := s.resolve(ctx, tenantID, cloudSpaceID, environment, "")
	if err != nil {
		return nil, err
	}
	end := s.now().UTC().Truncate(rg.step)
	start := end.Add(-rg.span)
	rep := &APMServicesReport{
		Range: rangeKey, StepSecs: int(rg.step / time.Second), From: start, To: end,
		ApdexThreshold: apdexThresholdMs, Services: []APMService{}, Available: true,
	}
	for t := start; !t.After(end); t = t.Add(rg.step) {
		rep.Timestamps = append(rep.Timestamps, t.Unix())
	}

	// Every web app in scope gets a row, with or without traffic.
	vcs, err := s.pods.VClusterNamespaces(ctx, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	byCR := map[string]string{}
	for _, vc := range vcs {
		byCR[vc.CRName] = vc.HostNamespace
	}
	apps, _, err := s.apps.FindAll(ctx, ports.AppFilter{TenantID: tenantID, CloudSpaceID: cloudSpaceID, PerPage: 500, Page: 1})
	if err != nil {
		return nil, err
	}
	rows := map[apmKey]int{}
	for _, app := range apps {
		if app.EffectiveKind() != models.AppKindWeb || app.Namespace == "" {
			continue
		}
		host := byCR[app.TenantCRName]
		if environment != "" && host != environment {
			continue
		}
		rows[apmKey{host, app.Namespace}] = len(rep.Services)
		rep.Services = append(rep.Services, APMService{
			AppID: app.ID, AppName: app.Name, Environment: host, Spark: make([]*float64, len(rep.Timestamps)),
		})
	}
	if sel == nil || len(rep.Services) == 0 {
		return rep, nil
	}
	find := func(labels map[string]string) (int, bool) {
		if i, ok := rows[apmKey{labels["exported_namespace"], labels["vns"]}]; ok {
			return i, true
		}
		// An app not pinned to an environment matches on namespace alone.
		i, ok := rows[apmKey{"", labels["vns"]}]
		return i, ok
	}

	keyOf := func(l map[string]string) string { return l["exported_namespace"] + "\x00" + l["vns"] }
	results, qerr := s.runVectors(ctx, apmQueries(sel.ingress, promWindow(rg.span)), end, keyOf)
	values := map[int]map[string]*float64{}
	for name, byKey := range results {
		for k, v := range byKey {
			ns, vns := splitKey(k)
			i, ok := find(map[string]string{"exported_namespace": ns, "vns": vns})
			if !ok {
				continue
			}
			if values[i] == nil {
				values[i] = map[string]*float64{}
			}
			v := v
			if prev := values[i][name]; prev != nil && name != "p50" && name != "p95" && name != "p99" && name != "prev_p95" {
				v += *prev
			}
			values[i][name] = &v
		}
	}
	for i, v := range values {
		rep.Services[i].APMFigures, rep.Services[i].HasTraffic = figuresFrom(v)
	}

	spark, serr := s.series.QueryRangeSeries(ctx,
		"sum by (exported_namespace, vns) ("+syncedVNS("rate(nginx_ingress_controller_requests{"+sel.ingress+"}"+promWindow(rg.window)+")")+")",
		start, end, rg.step)
	if serr == nil {
		for _, series := range spark {
			i, ok := find(series.Labels)
			if !ok {
				continue
			}
			for j, ts := range rep.Timestamps {
				if v, ok := series.Values[ts]; ok {
					v := v
					rep.Services[i].Spark[j] = &v
				}
			}
		}
	}
	if qerr != nil || serr != nil {
		rep.Available, rep.Reason = false, metricsUnavailMsg
	}
	sort.SliceStable(rep.Services, func(a, b int) bool {
		ra, rb := rep.Services[a].RequestsPerSec, rep.Services[b].RequestsPerSec
		switch {
		case ra != nil && rb != nil && *ra != *rb:
			return *ra > *rb
		case (ra != nil) != (rb != nil):
			return ra != nil
		}
		return rep.Services[a].AppName < rep.Services[b].AppName
	})
	return rep, nil
}

func splitKey(k string) (string, string) {
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			return k[:i], k[i+1:]
		}
	}
	return k, ""
}

// APMApp reports one app: summary figures, the request timeline, routes,
// status classes and the deploys in the period.
func (s *MonitoringMetricsService) APMApp(ctx context.Context, tenantID, cloudSpaceID, appID, rangeKey string) (*APMAppReport, error) {
	if appID == "" {
		return nil, ErrUnknownApp
	}
	if rangeKey == "" {
		rangeKey = "24h"
	}
	rg, ok := metricsRanges[rangeKey]
	if !ok {
		return nil, ErrInvalidRange
	}
	scope, sel, err := s.resolve(ctx, tenantID, cloudSpaceID, "", appID)
	if err != nil {
		return nil, err
	}
	timeline, err := s.Metrics(ctx, tenantID, cloudSpaceID, "", appID, rangeKey)
	if err != nil {
		return nil, err
	}
	rep := &APMAppReport{
		AppID: appID, AppName: scope.AppName, Timeline: timeline, Routes: []APMRoute{}, RoutesNote: apmRoutesNote,
		StatusClasses: map[string]float64{}, Deploys: []APMDeploy{}, ApdexThreshold: apdexThresholdMs,
		Available: timeline.Available, Reason: timeline.Reason,
	}
	if s.deploys != nil {
		events, derr := s.deploys.List(ctx, ports.DeployEventFilter{TenantID: tenantID, AppID: appID, Since: timeline.From, Limit: 100})
		if derr == nil {
			for _, e := range events {
				rep.Deploys = append(rep.Deploys, APMDeploy{At: e.CreatedAt, Kind: string(e.Kind), Version: e.Version, ActorEmail: e.ActorEmail})
			}
		}
	}
	if sel == nil {
		return rep, nil
	}
	end := timeline.To
	w := promWindow(rg.span)

	// Summary: the same queries as the services table, for this app only.
	whole := func(map[string]string) string { return "" }
	summary, qerr := s.runVectors(ctx, apmQueries(sel.ingress, w), end, whole)
	vals := map[string]*float64{}
	for name, m := range summary {
		if v, ok := m[""]; ok {
			v := v
			vals[name] = &v
		}
	}
	rep.Summary, _ = figuresFrom(vals)

	const req = "nginx_ingress_controller_requests"
	routeKey := func(l map[string]string) string { return l["path"] + "\x00" + l["method"] }
	routeQ := map[string]string{
		"rps":  "sum by (path, method) (rate(" + req + "{" + sel.ingress + "}" + w + "))",
		"bad5": "sum by (path, method) (rate(" + req + "{" + sel.ingress + `,status=~"5.."}` + w + "))",
		"p95": "1000 * histogram_quantile(0.95, sum by (path, method, le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{" +
			sel.ingress + "}" + w + ")))",
	}
	routes, rerr := s.runVectors(ctx, routeQ, end, routeKey)
	for k, rps := range routes["rps"] {
		if rps <= 0 {
			continue
		}
		path, method := splitKey(k)
		r := APMRoute{Path: path, Method: method, RequestsPerSec: rps}
		bad := routes["bad5"][k]
		pct := 100 * bad / rps
		r.Error5xxPct = &pct
		if p, ok := routes["p95"][k]; ok {
			p := p
			r.LatencyP95Ms = &p
		}
		rep.Routes = append(rep.Routes, r)
	}
	sort.Slice(rep.Routes, func(a, b int) bool { return rep.Routes[a].RequestsPerSec > rep.Routes[b].RequestsPerSec })
	if len(rep.Routes) > maxAPMRoutes {
		rep.Routes = rep.Routes[:maxAPMRoutes]
	}

	statusKey := func(l map[string]string) string { return l["status"] }
	statuses, serr := s.runVectors(ctx, map[string]string{
		"n": "sum by (status) (increase(" + req + "{" + sel.ingress + "}" + w + "))",
	}, end, statusKey)
	for code, n := range statuses["n"] {
		class := "other"
		if c, err := strconv.Atoi(code); err == nil && c >= 100 && c < 600 {
			class = strconv.Itoa(c/100) + "xx"
		}
		rep.StatusClasses[class] += math.Round(n)
	}
	if qerr != nil || rerr != nil || serr != nil {
		rep.Available, rep.Reason = false, metricsUnavailMsg
	}
	return rep, nil
}
