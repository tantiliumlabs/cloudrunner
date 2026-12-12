package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

var (
	ErrSLONotFound = ports.ErrSLONotFound
	ErrSLOExists   = ports.ErrSLOExists
	ErrSLOInvalid  = errors.New("invalid SLO")
)

const (
	sloSampleRetention = 400 * 24 * time.Hour
	// sloBackfillHours is how far back the sampler fills missed hours. Dev
	// Prometheus keeps 7 days, so a day is safe after the nightly stop.
	sloBackfillHours = 24
	// sloSampleAfter is how long past the hour the sampler waits, so the
	// last scrape of the hour has landed.
	sloSampleAfter = 5 * time.Minute
	// sloAlertPeriod: a burn alerts at most once per severity per period.
	sloAlertPeriod = 6 * time.Hour

	defaultAvailabilityTarget = 0.995
	defaultLatencyTarget      = 0.95
	defaultLatencyThresholdMs = 500
	defaultSLOWindowDays      = 30
	sloMinTarget              = 0.9
	sloMaxTarget              = 0.9999
)

// SLOInput is what a tenant sets on an SLO.
type SLOInput struct {
	AppID              string           `json:"app_id"`
	Kind               models.SLOKind   `json:"kind"`
	Target             float64          `json:"target"`
	WindowDays         int              `json:"window_days"`
	LatencyThresholdMs int              `json:"latency_threshold_ms"`
	Source             models.SLOSource `json:"source"`
	NotifyEmail        *string          `json:"notify_email"`
	Enabled            *bool            `json:"enabled"`
}

// SLOReport is an SLO with its figures over its window.
type SLOReport struct {
	models.SLO
	Status string `json:"status"`
	// SLI is the share of good events over the window; null with no data.
	SLI             *float64 `json:"sli"`
	BudgetRemaining *float64 `json:"budget_remaining"`
	// AllowedBadMinutes is how much total failure the budget allows over
	// the window, to explain the target.
	AllowedBadMinutes float64 `json:"allowed_bad_minutes"`
	// Burn is the burn rate over 1h, 6h and 24h (1 = on course to use
	// exactly the whole budget).
	Burn         map[string]*float64 `json:"burn"`
	Good         float64             `json:"good"`
	Total        float64             `json:"total"`
	SourceUsed   models.SLOSource    `json:"source_used,omitempty"`
	HoursCounted int                 `json:"hours_counted"`
	WindowHours  int                 `json:"window_hours"`
	Environment  string              `json:"environment,omitempty"`
	Available    bool                `json:"available"`
	Reason       string              `json:"reason,omitempty"`
}

// SLOList is a cloudspace's SLOs with counts by status.
type SLOList struct {
	SLOs    []SLOReport    `json:"slos"`
	Summary map[string]int `json:"summary"`
	// Enabled is false when the cloudspace has no SLO engine running.
	Enabled bool `json:"enabled"`
}

// SLOHistoryPoint is one UTC day.
type SLOHistoryPoint struct {
	Day   time.Time `json:"day"`
	SLI   *float64  `json:"sli"`
	Good  float64   `json:"good"`
	Total float64   `json:"total"`
	// BudgetRemaining is over the SLO window ending that day.
	BudgetRemaining *float64 `json:"budget_remaining"`
}

// SLOHistory is daily figures for one SLO.
type SLOHistory struct {
	SLO    models.SLO        `json:"slo"`
	Range  string            `json:"range"`
	Points []SLOHistoryPoint `json:"points"`
}

var sloHistoryRanges = map[string]int{"7d": 7, "30d": 30, "90d": 90}

// SLOService keeps tenant SLOs: their definitions, hourly samples, live burn
// rates and burn alerts. Every query is built here with the app's namespace
// pinned; tenants choose a kind and a target, never PromQL.
type SLOService struct {
	repo    ports.SLORepository
	apps    ports.AppRepository
	pods    ports.HostPodLister
	prom    ports.MetricsSeriesQuerier // nil without Prometheus
	uptime  ports.UptimeCounter
	signals ports.AppSignalPublisher // nil: no incidents from burns
	email   ports.EmailSender        // nil: no burn emails
	appURL  string
	logger  *zap.Logger
	now     func() time.Time
}

func NewSLOService(repo ports.SLORepository, apps ports.AppRepository, pods ports.HostPodLister, prom ports.MetricsSeriesQuerier, uptime ports.UptimeCounter, logger *zap.Logger) *SLOService {
	return &SLOService{repo: repo, apps: apps, pods: pods, prom: prom, uptime: uptime, logger: logger, now: time.Now}
}

// WithAlerts sends burn alerts as app signals (incidents) and emails.
func (s *SLOService) WithAlerts(signals ports.AppSignalPublisher, email ports.EmailSender, appURL string) *SLOService {
	s.signals, s.email, s.appURL = signals, email, appURL
	return s
}

// ---- definitions ----------------------------------------------------------

// validate fills defaults and checks an SLO's settings.
func validateSLO(slo *models.SLO) error {
	switch slo.Kind {
	case models.SLOAvailability:
		slo.LatencyThresholdMs = 0
		switch slo.Source {
		case "":
			slo.Source = models.SLOSourceAuto
		case models.SLOSourceAuto, models.SLOSourceRequests, models.SLOSourceUptime:
		default:
			return fmt.Errorf("%w: source must be auto, requests or uptime", ErrSLOInvalid)
		}
	case models.SLOLatency:
		// Address checks don't time requests.
		slo.Source = models.SLOSourceRequests
		snapped := SnapLatencyThreshold(slo.LatencyThresholdMs)
		if snapped == 0 {
			return fmt.Errorf("%w: latency threshold must be between 1 and 10000 ms", ErrSLOInvalid)
		}
		slo.LatencyThresholdMs = snapped
	default:
		return fmt.Errorf("%w: kind must be availability or latency", ErrSLOInvalid)
	}
	if slo.Target < sloMinTarget || slo.Target > sloMaxTarget {
		return fmt.Errorf("%w: target must be between 90%% and 99.99%%", ErrSLOInvalid)
	}
	if slo.WindowDays == 0 {
		slo.WindowDays = defaultSLOWindowDays
	}
	if slo.WindowDays != 7 && slo.WindowDays != 28 && slo.WindowDays != 30 {
		return fmt.Errorf("%w: window must be 7, 28 or 30 days", ErrSLOInvalid)
	}
	if len(slo.NotifyEmail) > 254 || (slo.NotifyEmail != "" && !strings.Contains(slo.NotifyEmail, "@")) {
		return fmt.Errorf("%w: notify email isn't an email address", ErrSLOInvalid)
	}
	return nil
}

// ownApp loads an app the tenant owns in this cloudspace.
func (s *SLOService) ownApp(ctx context.Context, tenantID, cloudSpaceID, appID string) (*models.App, error) {
	if appID == "" {
		return nil, ErrUnknownApp
	}
	app, err := s.apps.FindByID(ctx, appID, tenantID)
	if err != nil || app == nil || app.CloudSpaceID != cloudSpaceID {
		return nil, ErrUnknownApp
	}
	return app, nil
}

// Create adds an SLO to one of the tenant's apps. The creator's email gets
// burn alerts unless the input names another (or none).
func (s *SLOService) Create(ctx context.Context, tenantID, cloudSpaceID, userID, userEmail string, in SLOInput) (*models.SLO, error) {
	app, err := s.ownApp(ctx, tenantID, cloudSpaceID, in.AppID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	slo := &models.SLO{
		ID: uuid.NewString(), TenantID: tenantID, CloudSpaceID: cloudSpaceID, AppID: app.ID, AppName: app.Name,
		Kind: in.Kind, Target: in.Target, WindowDays: in.WindowDays, LatencyThresholdMs: in.LatencyThresholdMs,
		Source: in.Source, NotifyEmail: userEmail, Enabled: true, CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if in.NotifyEmail != nil {
		slo.NotifyEmail = strings.TrimSpace(*in.NotifyEmail)
	}
	if in.Enabled != nil {
		slo.Enabled = *in.Enabled
	}
	if err := validateSLO(slo); err != nil {
		return nil, err
	}
	if err := s.repo.CreateSLO(ctx, slo); err != nil {
		return nil, err
	}
	return slo, nil
}

// Update changes target, window, threshold, source, alert email or enabled.
// The app and kind stay as they were.
func (s *SLOService) Update(ctx context.Context, tenantID, cloudSpaceID, id string, in SLOInput) (*models.SLO, error) {
	slo, err := s.get(ctx, tenantID, cloudSpaceID, id)
	if err != nil {
		return nil, err
	}
	if in.Target != 0 {
		slo.Target = in.Target
	}
	if in.WindowDays != 0 {
		slo.WindowDays = in.WindowDays
	}
	if in.LatencyThresholdMs != 0 {
		slo.LatencyThresholdMs = in.LatencyThresholdMs
	}
	if in.Source != "" {
		slo.Source = in.Source
	}
	if in.NotifyEmail != nil {
		slo.NotifyEmail = strings.TrimSpace(*in.NotifyEmail)
	}
	if in.Enabled != nil {
		slo.Enabled = *in.Enabled
	}
	if err := validateSLO(slo); err != nil {
		return nil, err
	}
	slo.UpdatedAt = s.now().UTC()
	if err := s.repo.UpdateSLO(ctx, slo); err != nil {
		return nil, err
	}
	return slo, nil
}

// Delete removes an SLO and its samples.
func (s *SLOService) Delete(ctx context.Context, tenantID, cloudSpaceID, id string) error {
	if _, err := s.get(ctx, tenantID, cloudSpaceID, id); err != nil {
		return err
	}
	return s.repo.DeleteSLO(ctx, tenantID, id)
}

func (s *SLOService) get(ctx context.Context, tenantID, cloudSpaceID, id string) (*models.SLO, error) {
	slo, err := s.repo.GetSLO(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if slo == nil || slo.CloudSpaceID != cloudSpaceID {
		return nil, ErrSLONotFound
	}
	return slo, nil
}

// ---- measuring --------------------------------------------------------------

// sloTarget is where an app's traffic and checks are found.
type sloTarget struct {
	ingressSel    string
	podSel        string
	hostNamespace string
}

// targets resolves the selectors for a set of apps, one environment listing
// per cloudspace.
type targetCache struct {
	pods  ports.HostPodLister
	byCS  map[string][]ports.VClusterNamespace
	errCS map[string]error
}

func newTargetCache(pods ports.HostPodLister) *targetCache {
	return &targetCache{pods: pods, byCS: map[string][]ports.VClusterNamespace{}, errCS: map[string]error{}}
}

// target returns nil when the app has no environment to measure yet.
func (c *targetCache) target(ctx context.Context, app *models.App) (*sloTarget, error) {
	vcs, seen := c.byCS[app.CloudSpaceID]
	if !seen {
		if err, failed := c.errCS[app.CloudSpaceID]; failed {
			return nil, err
		}
		var err error
		vcs, err = c.pods.VClusterNamespaces(ctx, app.CloudSpaceID)
		if err != nil {
			c.errCS[app.CloudSpaceID] = err
			return nil, err
		}
		c.byCS[app.CloudSpaceID] = vcs
	}
	if app.Namespace == "" || len(vcs) == 0 {
		return nil, nil
	}
	namespaces := make([]string, 0, len(vcs))
	host := ""
	for _, vc := range vcs {
		namespaces = append(namespaces, vc.HostNamespace)
		if app.TenantCRName != "" && vc.CRName == app.TenantCRName {
			host = vc.HostNamespace
		}
	}
	if host != "" {
		namespaces = []string{host}
	}
	sel := selectorsFor(namespaces, app.Namespace)
	return &sloTarget{ingressSel: sel.ingress, podSel: sel.pods, hostNamespace: host}, nil
}

// leMatcher matches a histogram bucket bound however Prometheus formats it
// ("0.5", or "1" and "1.0" for whole seconds since Prometheus 3).
func leMatcher(ms int) string {
	secs := float64(ms) / 1000
	v := strconv.FormatFloat(secs, 'f', -1, 64)
	values := []string{v}
	if !strings.Contains(v, ".") {
		values = append(values, v+".0")
	}
	return `le=~` + anchoredRegex(values)
}

func promWindow(span time.Duration) string {
	return "[" + strconv.Itoa(int(span/time.Second)) + "s]"
}

// sliQueries are the good and total event queries for a window ending at
// evaluation time. Availability counts 5xx as bad; latency counts requests
// slower than the threshold as bad.
func sliQueries(slo *models.SLO, sel string, span time.Duration) (good, total, bad string) {
	w := promWindow(span)
	if slo.Kind == models.SLOLatency {
		good = "sum(increase(nginx_ingress_controller_request_duration_seconds_bucket{" + sel + "," + leMatcher(slo.LatencyThresholdMs) + "}" + w + "))"
		total = "sum(increase(nginx_ingress_controller_request_duration_seconds_count{" + sel + "}" + w + "))"
		return good, total, ""
	}
	total = "sum(increase(nginx_ingress_controller_requests{" + sel + "}" + w + "))"
	bad = "sum(increase(nginx_ingress_controller_requests{" + sel + `,status=~"5.."}` + w + "))"
	return "", total, bad
}

// scalar runs an instant query; an empty result is 0 (no events).
func (s *SLOService) scalar(ctx context.Context, q string, at time.Time) (float64, error) {
	res, err := s.prom.QueryVector(ctx, q, at)
	if err != nil {
		return 0, err
	}
	if len(res) == 0 {
		return 0, nil
	}
	return res[0].Value, nil
}

// requestCounts counts good and total requests in (at-span, at].
func (s *SLOService) requestCounts(ctx context.Context, slo *models.SLO, t *sloTarget, at time.Time, span time.Duration) (GoodTotal, error) {
	if s.prom == nil {
		return GoodTotal{}, errors.New("request metrics aren't switched on")
	}
	goodQ, totalQ, badQ := sliQueries(slo, t.ingressSel, span)
	total, err := s.scalar(ctx, totalQ, at)
	if err != nil {
		return GoodTotal{}, err
	}
	if total <= 0 {
		return GoodTotal{}, nil
	}
	if badQ != "" {
		bad, err := s.scalar(ctx, badQ, at)
		if err != nil {
			return GoodTotal{}, err
		}
		return GoodTotal{Good: math.Max(0, total-bad), Total: total}, nil
	}
	good, err := s.scalar(ctx, goodQ, at)
	if err != nil {
		return GoodTotal{}, err
	}
	return GoodTotal{Good: math.Min(good, total), Total: total}, nil
}

func (s *SLOService) uptimeCounts(ctx context.Context, slo *models.SLO, from, to time.Time) (GoodTotal, error) {
	if s.uptime == nil {
		return GoodTotal{}, nil
	}
	checks, up, err := s.uptime.UptimeCounts(ctx, slo.AppID, from, to)
	if err != nil {
		return GoodTotal{}, err
	}
	return GoodTotal{Good: float64(up), Total: float64(checks)}, nil
}

// measure counts good and total events in (end-span, end] from the SLO's
// source. "auto" uses requests when there were enough to judge by, else
// address checks, else whatever requests there were.
func (s *SLOService) measure(ctx context.Context, slo *models.SLO, t *sloTarget, end time.Time, span time.Duration) (GoodTotal, models.SLOSource, error) {
	switch {
	case slo.Kind == models.SLOLatency || slo.Source == models.SLOSourceRequests:
		if t == nil {
			return GoodTotal{}, models.SLOSourceRequests, nil
		}
		g, err := s.requestCounts(ctx, slo, t, end, span)
		return g, models.SLOSourceRequests, err
	case slo.Source == models.SLOSourceUptime:
		g, err := s.uptimeCounts(ctx, slo, end.Add(-span), end)
		return g, models.SLOSourceUptime, err
	}
	var reqs GoodTotal
	var reqErr error
	if t != nil && s.prom != nil {
		reqs, reqErr = s.requestCounts(ctx, slo, t, end, span)
		if reqErr == nil && reqs.Total >= minRequestsFor(span) {
			return reqs, models.SLOSourceRequests, nil
		}
	}
	checks, err := s.uptimeCounts(ctx, slo, end.Add(-span), end)
	if err == nil && checks.Total > 0 {
		return checks, models.SLOSourceUptime, nil
	}
	if reqErr != nil {
		return GoodTotal{}, models.SLOSourceRequests, reqErr
	}
	return reqs, models.SLOSourceRequests, err
}

// ---- reports ----------------------------------------------------------------

// List reports a cloudspace's SLOs, optionally for one environment or app.
func (s *SLOService) List(ctx context.Context, tenantID, cloudSpaceID, environment, appID string) (*SLOList, error) {
	slos, err := s.repo.ListSLOs(ctx, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	out := &SLOList{SLOs: []SLOReport{}, Summary: map[string]int{}, Enabled: true}
	cache := newTargetCache(s.pods)
	now := s.now().UTC()

	type job struct {
		i   int
		slo models.SLO
		app *models.App
		t   *sloTarget
	}
	var jobs []job
	for _, slo := range slos {
		if appID != "" && slo.AppID != appID {
			continue
		}
		app, err := s.apps.FindByID(ctx, slo.AppID, tenantID)
		if err != nil || app == nil {
			continue // the app was deleted; its SLO goes with the next cleanup
		}
		t, _ := cache.target(ctx, app)
		host := ""
		if t != nil {
			host = t.hostNamespace
		}
		if environment != "" && host != environment {
			continue
		}
		jobs = append(jobs, job{i: len(jobs), slo: slo, app: app, t: t})
	}
	reports := make([]SLOReport, len(jobs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, j := range jobs {
		wg.Add(1)
		slots <- struct{}{}
		go func(j job) {
			defer wg.Done()
			defer func() { <-slots }()
			reports[j.i] = s.report(ctx, j.slo, j.t, now)
		}(j)
	}
	wg.Wait()
	for _, r := range reports {
		out.SLOs = append(out.SLOs, r)
		out.Summary[r.Status]++
	}
	out.Summary["total"] = len(out.SLOs)
	sort.SliceStable(out.SLOs, func(a, b int) bool {
		if out.SLOs[a].AppName != out.SLOs[b].AppName {
			return out.SLOs[a].AppName < out.SLOs[b].AppName
		}
		return out.SLOs[a].Kind < out.SLOs[b].Kind
	})
	return out, nil
}

// report computes one SLO's window figures from its samples, and its burn
// rates live when Prometheus answers (from samples otherwise).
func (s *SLOService) report(ctx context.Context, slo models.SLO, t *sloTarget, now time.Time) SLOReport {
	rep := SLOReport{
		SLO: slo, Burn: map[string]*float64{}, Available: true,
		AllowedBadMinutes: AllowedBadMinutes(slo.Target, slo.WindowDays),
		WindowHours:       slo.WindowDays * 24,
	}
	if t != nil {
		rep.Environment = t.hostNamespace
	}
	hourNow := now.Truncate(time.Hour)
	from := hourNow.Add(-time.Duration(slo.WindowDays) * 24 * time.Hour)
	samples, err := s.repo.SLOSamples(ctx, []string{slo.ID}, from, hourNow)
	if err != nil {
		rep.Available, rep.Reason, rep.Status = false, "Couldn't read this SLO's history.", SLOStatusNoData
		return rep
	}
	var window, last24, last6, last1 GoodTotal
	for _, smp := range samples {
		g := GoodTotal{Good: smp.Good, Total: smp.Total}
		window = window.add(g)
		age := hourNow.Sub(smp.Hour)
		if age <= 24*time.Hour {
			last24 = last24.add(g)
		}
		if age <= 6*time.Hour {
			last6 = last6.add(g)
		}
		if age <= time.Hour {
			last1 = last1.add(g)
		}
		if smp.Total > 0 {
			rep.HoursCounted++
		}
		rep.SourceUsed = smp.Source
	}
	rep.Good, rep.Total = window.Good, window.Total
	if sli, ok := window.SLI(); ok {
		rep.SLI = &sli
	}
	if rem, ok := BudgetRemaining(window, slo.Target); ok {
		rep.BudgetRemaining = &rem
	}
	burnOf := func(g GoodTotal) *float64 {
		if b, ok := BurnRate(g, slo.Target); ok {
			return &b
		}
		return nil
	}
	rep.Burn["24h"] = burnOf(last24)
	rep.Burn["6h"] = burnOf(last6)
	rep.Burn["1h"] = burnOf(last1)

	// Live 1h and 6h rates are more current than whole hours.
	for _, w := range []BurnWindow{burn1h, burn6h} {
		g, src, err := s.measure(ctx, &slo, t, now, w.Span)
		if err != nil {
			if slo.Kind == models.SLOLatency || slo.Source == models.SLOSourceRequests {
				rep.Available, rep.Reason = false, metricsUnavailMsg
			}
			continue
		}
		if b := burnOf(g); b != nil {
			rep.Burn[w.Key] = b
			if rep.SourceUsed == "" {
				rep.SourceUsed = src
			}
		}
	}
	rep.Status = SLOStatus(window, slo.Target, rep.Burn["6h"])
	return rep
}

// History reports one SLO by UTC day over rangeKey.
func (s *SLOService) History(ctx context.Context, tenantID, cloudSpaceID, id, rangeKey string) (*SLOHistory, error) {
	if rangeKey == "" {
		rangeKey = "30d"
	}
	days, ok := sloHistoryRanges[rangeKey]
	if !ok {
		return nil, ErrInvalidRange
	}
	slo, err := s.get(ctx, tenantID, cloudSpaceID, id)
	if err != nil {
		return nil, err
	}
	today := s.now().UTC().Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, -(days - 1))
	// Budget on each day looks back a whole SLO window.
	samples, err := s.repo.SLOSamples(ctx, []string{slo.ID}, first.AddDate(0, 0, -slo.WindowDays), today.Add(24*time.Hour))
	if err != nil {
		return nil, err
	}
	byDay := map[int64]GoodTotal{}
	for _, smp := range samples {
		d := smp.Hour.UTC().Truncate(24 * time.Hour).Unix()
		byDay[d] = byDay[d].add(GoodTotal{Good: smp.Good, Total: smp.Total})
	}
	hist := &SLOHistory{SLO: *slo, Range: rangeKey}
	for d := first; !d.After(today); d = d.Add(24 * time.Hour) {
		g := byDay[d.Unix()]
		p := SLOHistoryPoint{Day: d, Good: g.Good, Total: g.Total}
		if sli, ok := g.SLI(); ok {
			p.SLI = &sli
		}
		var window GoodTotal
		for back := 0; back < slo.WindowDays; back++ {
			window = window.add(byDay[d.AddDate(0, 0, -back).Unix()])
		}
		if rem, ok := BudgetRemaining(window, slo.Target); ok {
			p.BudgetRemaining = &rem
		}
		hist.Points = append(hist.Points, p)
	}
	return hist, nil
}

// ---- background: defaults, samples and alerts -------------------------------

// Run samples each hour shortly after it ends, and checks burn rates every
// minute. Both are repeatable: samples are keyed by SLO and hour, and alerts
// by SLO, severity and period, so several replicas do no harm.
func (s *SLOService) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var lastSampled, lastPrune time.Time
	for {
		now := s.now().UTC()
		if hour := now.Add(-sloSampleAfter).Truncate(time.Hour); hour.After(lastSampled) {
			lastSampled = hour
			s.ApplyDefaults(ctx)
			s.SampleOnce(ctx)
		}
		if now.Sub(lastPrune) > 24*time.Hour {
			lastPrune = now
			if err := s.repo.PruneSLOSamples(ctx, now.Add(-sloSampleRetention)); err != nil {
				s.logger.Error("slo: prune failed", zap.Error(err))
			}
		}
		s.EvaluateOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// DefaultSLOs are what an app gets once it's serving: availability for every
// web app, and latency too.
func defaultSLOs(app *models.App, now time.Time) []models.SLO {
	base := models.SLO{
		TenantID: app.TenantID, CloudSpaceID: app.CloudSpaceID, AppID: app.ID, AppName: app.Name,
		WindowDays: defaultSLOWindowDays, Enabled: true, CreatedBy: "system", CreatedAt: now, UpdatedAt: now,
	}
	avail, lat := base, base
	avail.ID, avail.Kind, avail.Target, avail.Source = uuid.NewString(), models.SLOAvailability, defaultAvailabilityTarget, models.SLOSourceAuto
	lat.ID, lat.Kind, lat.Target, lat.Source = uuid.NewString(), models.SLOLatency, defaultLatencyTarget, models.SLOSourceRequests
	lat.LatencyThresholdMs = defaultLatencyThresholdMs
	return []models.SLO{avail, lat}
}

// ApplyDefaults gives each serving web app its default SLOs, once. An app
// whose tenant deletes them doesn't get them back.
func (s *SLOService) ApplyDefaults(ctx context.Context) {
	const perPage = 200
	now := s.now().UTC()
	for page := 1; ; page++ {
		apps, _, err := s.apps.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			s.logger.Error("slo: couldn't list apps", zap.Error(err))
			return
		}
		for _, app := range apps {
			if !shouldBeServing(app) || app.Status != models.AppStatusRunning {
				continue
			}
			first, err := s.repo.MarkDefaultsApplied(ctx, app.ID)
			if err != nil {
				s.logger.Error("slo: couldn't mark defaults", zap.String("app_id", app.ID), zap.Error(err))
				continue
			}
			if !first {
				continue
			}
			for _, slo := range defaultSLOs(app, now) {
				slo := slo
				if err := s.repo.CreateSLO(ctx, &slo); err != nil && !errors.Is(err, ErrSLOExists) {
					s.logger.Error("slo: couldn't add a default SLO", zap.String("app_id", app.ID), zap.Error(err))
				}
			}
		}
		if len(apps) < perPage {
			return
		}
	}
}

// SampleOnce records every finished hour of the last day that has no sample
// yet. An hour with nothing to count gets no row, so it stays a gap.
func (s *SLOService) SampleOnce(ctx context.Context) {
	slos, err := s.repo.ListEnabledSLOs(ctx)
	if err != nil {
		s.logger.Error("slo: couldn't list SLOs", zap.Error(err))
		return
	}
	cache := newTargetCache(s.pods)
	end := s.now().UTC().Add(-sloSampleAfter).Truncate(time.Hour) // first unfinished hour
	from := end.Add(-sloBackfillHours * time.Hour)
	for i := range slos {
		slo := &slos[i]
		app, err := s.apps.FindByID(ctx, slo.AppID, slo.TenantID)
		if err != nil || app == nil {
			continue
		}
		t, err := cache.target(ctx, app)
		if err != nil {
			s.logger.Warn("slo: couldn't resolve environment", zap.String("slo_id", slo.ID), zap.Error(err))
			continue
		}
		done, err := s.repo.SampledHours(ctx, slo.ID, from, end)
		if err != nil {
			s.logger.Error("slo: couldn't read sampled hours", zap.String("slo_id", slo.ID), zap.Error(err))
			continue
		}
		var samples []models.SLOSample
		for h := from; h.Before(end); h = h.Add(time.Hour) {
			if done[h.Unix()] || h.Before(slo.CreatedAt.Truncate(time.Hour)) {
				continue
			}
			g, src, err := s.measure(ctx, slo, t, h.Add(time.Hour), time.Hour)
			if err != nil {
				// Try again next hour, while Prometheus still has it.
				s.logger.Warn("slo: couldn't measure an hour", zap.String("slo_id", slo.ID), zap.Time("hour", h), zap.Error(err))
				break
			}
			if g.Total <= 0 {
				continue
			}
			samples = append(samples, models.SLOSample{SLOID: slo.ID, Hour: h, Good: g.Good, Total: g.Total, Source: src})
		}
		if err := s.repo.RecordSLOSamples(ctx, samples); err != nil {
			s.logger.Error("slo: couldn't record samples", zap.String("slo_id", slo.ID), zap.Error(err))
		}
	}
}

// EvaluateOnce checks every SLO's burn over 5m, 30m, 1h and 6h and alerts
// on a fast or slow burn.
func (s *SLOService) EvaluateOnce(ctx context.Context) {
	if s.signals == nil && s.email == nil {
		return
	}
	slos, err := s.repo.ListEnabledSLOs(ctx)
	if err != nil {
		s.logger.Error("slo: couldn't list SLOs", zap.Error(err))
		return
	}
	cache := newTargetCache(s.pods)
	now := s.now().UTC()
	for i := range slos {
		slo := &slos[i]
		app, err := s.apps.FindByID(ctx, slo.AppID, slo.TenantID)
		if err != nil || app == nil {
			continue
		}
		t, err := cache.target(ctx, app)
		if err != nil {
			continue
		}
		burns := map[string]*float64{}
		measured := true
		for _, w := range []BurnWindow{burn5m, burn30m, burn1h, burn6h} {
			g, _, err := s.measure(ctx, slo, t, now, w.Span)
			if err != nil {
				measured = false
				break
			}
			if b, ok := BurnRate(g, slo.Target); ok {
				b := b
				burns[w.Key] = &b
			}
		}
		if !measured {
			continue
		}
		if severity := BurnAlert(burns); severity != "" {
			s.alert(ctx, slo, app, t, severity, burns, now)
		}
	}
}

func (s *SLOService) alert(ctx context.Context, slo *models.SLO, app *models.App, t *sloTarget, severity string, burns map[string]*float64, now time.Time) {
	period := now.Truncate(sloAlertPeriod)
	first, err := s.repo.MarkSLOAlert(ctx, slo.ID, severity, period)
	if err != nil {
		s.logger.Error("slo: couldn't record an alert", zap.String("slo_id", slo.ID), zap.Error(err))
		return
	}
	if !first {
		return
	}
	summary := burnSummary(slo, severity, burns)
	if s.signals != nil {
		host := ""
		if t != nil {
			host = t.hostNamespace
		}
		s.signals.PublishSignal(ctx, &models.AppSignal{
			ID: uuid.NewString(), Kind: models.SignalSLOBurn, Severity: severity,
			TenantID: slo.TenantID, CloudSpaceID: slo.CloudSpaceID, AppID: app.ID, AppName: app.Name,
			HostNamespace: host, Summary: summary, DetectedAt: now,
			Evidence: []models.SignalEvidence{{Kind: "slo", Label: sloLabel(slo), Ref: "slo/" + slo.ID}},
		})
	}
	if s.email != nil && slo.NotifyEmail != "" {
		subject := fmt.Sprintf("%s is using its error budget too fast", app.Name)
		var sb strings.Builder
		fmt.Fprintf(&sb, "Hi,\n\n%s\n\n", summary)
		fmt.Fprintf(&sb, "The objective: %s.\n\n", sloLabel(slo))
		if link := appLink(s.appURL, "/monitoring/slos"); link != "" {
			fmt.Fprintf(&sb, "See the SLO: %s\n\n", link)
		}
		sb.WriteString("You get at most one email like this every 6 hours for each objective.\n\n— Tantilium")
		if err := s.email.SendEmail(ctx, slo.NotifyEmail, subject, sb.String(), "slo_burn"); err != nil {
			s.logger.Error("slo: couldn't email a burn alert", zap.String("slo_id", slo.ID), zap.Error(err))
		}
	}
	s.logger.Info("slo burn alert", zap.String("slo_id", slo.ID), zap.String("severity", severity))
}

// sloLabel is "99.5% of requests succeed over 30 days" and the like.
func sloLabel(slo *models.SLO) string {
	pct := strconv.FormatFloat(slo.Target*100, 'f', -1, 64)
	if slo.Kind == models.SLOLatency {
		return fmt.Sprintf("%s%% of requests answered within %d ms over %d days", pct, slo.LatencyThresholdMs, slo.WindowDays)
	}
	return fmt.Sprintf("%s%% of requests succeed over %d days", pct, slo.WindowDays)
}

func burnSummary(slo *models.SLO, severity string, burns map[string]*float64) string {
	key := burn1h.Key
	if severity == "high" {
		key = burn6h.Key
	}
	rate := 0.0
	if b := burns[key]; b != nil {
		rate = *b
	}
	// At this rate the whole window's budget lasts window/rate.
	hoursLeft := float64(slo.WindowDays*24) / math.Max(rate, 1)
	what := "failing requests"
	if slo.Kind == models.SLOLatency {
		what = "slow requests"
	}
	return fmt.Sprintf("%s has had %s at %.0f times the rate its objective allows over the last %s. At this rate the whole error budget would last about %s.",
		slo.AppName, what, rate, key, humanHours(hoursLeft))
}

func humanHours(h float64) string {
	if h < 48 {
		return fmt.Sprintf("%.0f hours", math.Max(1, math.Round(h)))
	}
	return fmt.Sprintf("%.0f days", math.Round(h/24))
}
