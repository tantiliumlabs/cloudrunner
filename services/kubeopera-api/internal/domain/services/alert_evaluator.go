package services

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const (
	alertInterval     = time.Minute
	alertSendInterval = 10 * time.Second
	alertConcurrency  = 4
	alertRetention    = 90 * 24 * time.Hour
	// alertClearAfter is how long a problem must stay away before its alert
	// is over, so one that comes and goes is one alert.
	alertClearAfter = 5 * time.Minute
	// alertMinRequests: below this, one failure is a large percentage.
	alertMinRequests = 10
	// alertMinChecks is how many address checks in a row must fail.
	alertMinChecks = 3
)

// defaultAlertRules are what a cloudspace starts with.
func defaultAlertRules(tenantID, cloudSpaceID string, now time.Time) []models.AlertRule {
	base := models.AlertRule{
		TenantID: tenantID, CloudSpaceID: cloudSpaceID, WindowMinutes: 5, Severity: models.AlertCritical, Enabled: true,
		CreatedBy: "system", CreatedAt: now, UpdatedAt: now,
	}
	down, errs := base, base
	down.ID, down.Kind = uuid.NewString(), models.AlertAppDown
	errs.ID, errs.Kind, errs.Threshold = uuid.NewString(), models.AlertErrorRate, 5
	return []models.AlertRule{down, errs}
}

// alertTitle is also the subject of an email.
func alertTitle(kind models.AlertKind, app string) string {
	switch kind {
	case models.AlertAppDown:
		return app + " isn't answering"
	case models.AlertErrorRate:
		return app + " is failing requests"
	case models.AlertLatencyP95:
		return app + " is slow"
	case models.AlertCPU:
		return app + " is close to its CPU limit"
	case models.AlertMemory:
		return app + " is close to its memory limit"
	case models.AlertRestarts:
		return app + " keeps restarting"
	case models.AlertMemoryForecast:
		return app + " is going to run out of memory"
	}
	return app + " has a problem"
}

func alertSummary(r *models.AlertRule, app string, value float64) string {
	num := func(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }
	w := r.WindowMinutes
	switch r.Kind {
	case models.AlertAppDown:
		return fmt.Sprintf("%s hasn't answered at its address for %d minutes.", app, w)
	case models.AlertErrorRate:
		return fmt.Sprintf("%s failed %s%% of requests in the last %d minutes. Your limit is %s%%.", app, num(value), w, num(r.Threshold))
	case models.AlertLatencyP95:
		return fmt.Sprintf("The slowest 5%% of requests to %s took %s ms or more in the last %d minutes. Your limit is %s ms.", app, num(math.Round(value)), w, num(r.Threshold))
	case models.AlertCPU:
		return fmt.Sprintf("%s has used more than %s%% of its CPU limit for %d minutes. It's now at %s%%.", app, num(r.Threshold), w, num(value))
	case models.AlertMemory:
		return fmt.Sprintf("%s has used more than %s%% of its memory limit for %d minutes. It's now at %s%%.", app, num(r.Threshold), w, num(value))
	case models.AlertRestarts:
		return fmt.Sprintf("%s restarted %s times in the last %d minutes. Your limit is %s.", app, num(value), w, num(r.Threshold))
	case models.AlertMemoryForecast:
		return fmt.Sprintf("%s will run out of memory in about %s if it keeps growing like this.", app, minutesText(value))
	}
	return app + " has a problem."
}

// Run checks rules every minute and sends messages every few seconds. Both
// are safe with several replicas: the database allows one open alert per rule
// and app, and each message is claimed once.
func (s *AlertService) Run(ctx context.Context) {
	go func() {
		tick := time.NewTicker(alertSendInterval)
		defer tick.Stop()
		for {
			for s.DeliverOnce(ctx) == alertDeliveryBatch && ctx.Err() == nil {
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	tick := time.NewTicker(alertInterval)
	defer tick.Stop()
	var lastPrune time.Time
	for {
		s.EvaluateOnce(ctx)
		if now := s.now(); now.Sub(lastPrune) > 24*time.Hour {
			lastPrune = now
			if err := s.repo.PruneAlerts(ctx, now.Add(-alertRetention)); err != nil {
				s.logger.Error("alerts: prune failed", zap.Error(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// alertApplies reports whether a kind of rule means anything for an app now.
func alertApplies(kind models.AlertKind, app *models.App) bool {
	switch kind {
	case models.AlertAppDown, models.AlertErrorRate, models.AlertLatencyP95:
		return shouldBeServing(app)
	}
	return app.TenantID != "" && app.CloudSpaceID != "" && !app.EffectiveKind().IsBatch() &&
		app.Status != models.AppStatusStopped && app.Status != models.AppStatusCreating
}

type alertKey struct{ ruleID, appID string }

type alertJob struct {
	rule   *models.AlertRule
	app    *models.App
	target *alertTarget
	// summary replaces alertSummary's when measuring found more to say.
	summary string
}

// alertTarget is where an app's figures are found.
type alertTarget struct {
	ingress, pods, hostNamespace string
}

func (s *AlertService) allApps(ctx context.Context) ([]*models.App, error) {
	const perPage = 200
	var out []*models.App
	for page := 1; ; page++ {
		apps, _, err := s.apps.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			return nil, err
		}
		out = append(out, apps...)
		if len(apps) < perPage {
			return out, nil
		}
	}
}

// EvaluateOnce checks every rule against every app it covers.
func (s *AlertService) EvaluateOnce(ctx context.Context) {
	apps, err := s.allApps(ctx)
	if err != nil {
		s.logger.Error("alerts: couldn't list apps", zap.Error(err))
		return
	}
	s.applyDefaults(ctx, apps)
	rules, err := s.repo.ListAllAlertRules(ctx)
	if err != nil {
		s.logger.Error("alerts: couldn't list rules", zap.Error(err))
		return
	}
	openList, err := s.repo.ListOpenAlerts(ctx)
	if err != nil {
		s.logger.Error("alerts: couldn't list open alerts", zap.Error(err))
		return
	}
	open := map[alertKey]*models.AlertEvent{}
	for i := range openList {
		open[alertKey{openList[i].RuleID, openList[i].AppID}] = &openList[i]
	}

	jobs := s.jobs(ctx, apps, rules)
	covered := map[alertKey]bool{}
	var wg sync.WaitGroup
	slots := make(chan struct{}, alertConcurrency)
	for i := range jobs {
		j := jobs[i]
		key := alertKey{j.rule.ID, j.app.ID}
		covered[key] = true
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			s.evaluate(ctx, j, open[key])
		}()
	}
	wg.Wait()

	// The rule was deleted or turned off, or the app stopped: the alert is
	// over, but nothing got better, so nobody is told that it did.
	for key, e := range open {
		if covered[key] {
			continue
		}
		if _, err := s.repo.ResolveAlert(ctx, e.ID, s.now(), false); err != nil {
			s.logger.Error("alerts: couldn't close an alert", zap.String("event_id", e.ID), zap.Error(err))
		}
	}
}

func (s *AlertService) applyDefaults(ctx context.Context, apps []*models.App) {
	for _, app := range apps {
		if app.TenantID == "" || app.CloudSpaceID == "" || s.defaulted[app.CloudSpaceID] {
			continue
		}
		if _, err := s.repo.ApplyAlertDefaults(ctx, app.CloudSpaceID, defaultAlertRules(app.TenantID, app.CloudSpaceID, s.now().UTC())); err != nil {
			s.logger.Error("alerts: couldn't add default rules", zap.String("cloud_space_id", app.CloudSpaceID), zap.Error(err))
			continue
		}
		s.defaulted[app.CloudSpaceID] = true
	}
}

// jobs pairs each app with the rules that cover it. An app's own rule
// replaces the cloudspace's rule of the same kind, even when it's off.
func (s *AlertService) jobs(ctx context.Context, apps []*models.App, rules []models.AlertRule) []alertJob {
	type scope struct{ tenantID, cloudSpaceID, appID string }
	byScope := map[scope]map[models.AlertKind]*models.AlertRule{}
	for i := range rules {
		r := &rules[i]
		k := scope{r.TenantID, r.CloudSpaceID, r.AppID}
		if byScope[k] == nil {
			byScope[k] = map[models.AlertKind]*models.AlertRule{}
		}
		byScope[k][r.Kind] = r
	}
	cache := newTargetCache(s.pods)
	var jobs []alertJob
	for _, app := range apps {
		own := byScope[scope{app.TenantID, app.CloudSpaceID, app.ID}]
		everyApp := byScope[scope{app.TenantID, app.CloudSpaceID, ""}]
		var target *alertTarget
		resolved := false
		for kind := range alertThresholds {
			rule := own[kind]
			if rule == nil {
				rule = everyApp[kind]
			}
			if rule == nil || !rule.Enabled || !alertApplies(kind, app) {
				continue
			}
			if !resolved {
				resolved = true
				if t, err := cache.target(ctx, app); err == nil && t != nil {
					target = &alertTarget{ingress: t.ingressSel, pods: t.podSel, hostNamespace: t.hostNamespace}
				}
			}
			jobs = append(jobs, alertJob{rule: rule, app: app, target: target})
		}
	}
	return jobs
}

func (s *AlertService) evaluate(ctx context.Context, j alertJob, open *models.AlertEvent) {
	now := s.now().UTC()
	value, bad, err := s.measure(ctx, &j, now)
	if err != nil {
		// Not being able to look says nothing about the app.
		s.logger.Warn("alerts: couldn't check a rule", zap.String("rule_id", j.rule.ID), zap.String("app_id", j.app.ID), zap.Error(err))
		return
	}
	switch {
	case bad && open == nil:
		err = s.fire(ctx, j, value, now)
	case bad && open.OKSince != nil:
		err = s.repo.SetAlertOKSince(ctx, open.ID, nil)
	case !bad && open != nil && open.OKSince == nil:
		err = s.repo.SetAlertOKSince(ctx, open.ID, &now)
	case !bad && open != nil && now.Sub(*open.OKSince) >= alertClearAfter:
		err = s.clear(ctx, j, open, now)
	}
	if err != nil {
		s.logger.Error("alerts: couldn't update an alert", zap.String("rule_id", j.rule.ID), zap.String("app_id", j.app.ID), zap.Error(err))
	}
}

func (s *AlertService) fire(ctx context.Context, j alertJob, value float64, now time.Time) error {
	summary := j.summary
	if summary == "" {
		summary = alertSummary(j.rule, j.app.Name, value)
	}
	e := &models.AlertEvent{
		ID: uuid.NewString(), RuleID: j.rule.ID, TenantID: j.app.TenantID, CloudSpaceID: j.app.CloudSpaceID, AppID: j.app.ID,
		AppName: j.app.Name, Kind: j.rule.Kind, Severity: j.rule.Severity, Threshold: j.rule.Threshold, Value: value,
		WindowMinutes: j.rule.WindowMinutes, Summary: summary, StartedAt: now,
	}
	first, err := s.repo.OpenAlert(ctx, e)
	if err != nil || !first {
		return err
	}
	s.logger.Info("alert fired", zap.String("event_id", e.ID), zap.String("kind", string(e.Kind)), zap.String("app_id", e.AppID))
	if e.Severity == models.AlertCritical {
		severity := "high"
		if e.Kind == models.AlertAppDown {
			severity = "critical"
		}
		s.signal(ctx, j, e, models.SignalKind("alert_"+string(e.Kind)), severity, e.Summary, now)
	}
	return nil
}

func (s *AlertService) clear(ctx context.Context, j alertJob, e *models.AlertEvent, now time.Time) error {
	done, err := s.repo.ResolveAlert(ctx, e.ID, now, true)
	if err != nil || !done {
		return err
	}
	s.logger.Info("alert over", zap.String("event_id", e.ID))
	if e.Severity == models.AlertCritical {
		s.signal(ctx, j, e, models.SignalRecovered, "", "Back to normal: "+alertTitle(e.Kind, e.AppName)+".", now)
	}
	return nil
}

func (s *AlertService) signal(ctx context.Context, j alertJob, e *models.AlertEvent, kind models.SignalKind, severity, summary string, now time.Time) {
	if s.signals == nil {
		return
	}
	host := ""
	if j.target != nil {
		host = j.target.hostNamespace
	}
	s.signals.PublishSignal(ctx, &models.AppSignal{
		ID: uuid.NewString(), Kind: kind, Severity: severity, TenantID: e.TenantID, CloudSpaceID: e.CloudSpaceID,
		AppID: e.AppID, AppName: e.AppName, HostNamespace: host, Summary: summary, DetectedAt: now,
		Evidence: []models.SignalEvidence{{Kind: "alert", Label: e.Summary, Ref: "alert/" + e.ID}},
	})
}

// ---- measuring ----------------------------------------------------------------

// measure checks one rule for one app. No data (no traffic, no limit set) is
// not a problem; not being able to ask is an error.
func (s *AlertService) measure(ctx context.Context, j *alertJob, now time.Time) (value float64, bad bool, err error) {
	window := time.Duration(j.rule.WindowMinutes) * time.Minute
	if j.rule.Kind == models.AlertAppDown {
		if s.uptime == nil {
			return 0, false, nil
		}
		checks, up, err := s.uptime.UptimeCounts(ctx, j.app.ID, now.Add(-window), now)
		return 0, err == nil && checks >= alertMinChecks && up == 0, err
	}
	if s.prom == nil || j.target == nil {
		return 0, false, fmt.Errorf("no metrics for this app yet")
	}
	w, limit := promWindow(window), j.rule.Threshold
	switch j.rule.Kind {
	case models.AlertErrorRate, models.AlertLatencyP95:
		total, ok, err := s.instant(ctx, "sum(increase(nginx_ingress_controller_requests{"+j.target.ingress+"}"+w+"))", now)
		if err != nil || !ok || total < alertMinRequests {
			return 0, false, err
		}
		if j.rule.Kind == models.AlertLatencyP95 {
			v, ok, err := s.instant(ctx, "1000 * histogram_quantile(0.95, sum by (le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{"+
				j.target.ingress+"}"+w+")))", now)
			return v, ok && v > limit, err
		}
		failed, _, err := s.instant(ctx, "sum(increase(nginx_ingress_controller_requests{"+j.target.ingress+`,status=~"5.."}`+w+"))", now)
		v := math.Min(100, 100*failed/total)
		return v, v > limit, err
	case models.AlertRestarts:
		v, ok, err := s.instant(ctx, "sum(increase(kube_pod_container_status_restarts_total{"+j.target.pods+"}"+w+"))", now)
		v = math.Round(v) // increase() estimates, so it isn't whole
		return v, ok && v >= limit, err
	case models.AlertCPU:
		return s.sustained(ctx, "100 * sum(rate(container_cpu_usage_seconds_total{"+j.target.pods+`,container!=""}`+promWindow(liveWindow)+
			`)) / sum(kube_pod_container_resource_limits{`+j.target.pods+`,resource="cpu"})`, window, limit, now)
	case models.AlertMemory:
		return s.sustained(ctx, "100 * sum(container_memory_working_set_bytes{"+j.target.pods+
			`,container!=""}) / sum(kube_pod_container_resource_limits{`+j.target.pods+`,resource="memory"})`, window, limit, now)
	case models.AlertMemoryForecast:
		trends, err := memoryTrends(ctx, s.prom, j.target.pods, window, now)
		if err != nil {
			return 0, false, err
		}
		next := firstToRunOut(trends)
		if next == nil || *next.MinutesLeft > limit {
			return 0, false, nil
		}
		j.summary = forecastSummary(j.app.Name, next)
		return *next.MinutesLeft, true, nil
	}
	return 0, false, fmt.Errorf("unknown alert kind %q", j.rule.Kind)
}

// instant is a query's single value; false when there is none.
func (s *AlertService) instant(ctx context.Context, q string, at time.Time) (float64, bool, error) {
	res, err := s.prom.QueryVector(ctx, q, at)
	if err != nil || len(res) == 0 || math.IsNaN(res[0].Value) || math.IsInf(res[0].Value, 0) {
		return 0, false, err
	}
	return res[0].Value, true, nil
}

// sustained reports whether a query stayed above limit for the whole window,
// and its latest value. With too little of the window measured it didn't.
func (s *AlertService) sustained(ctx context.Context, q string, window time.Duration, limit float64, now time.Time) (float64, bool, error) {
	const step = time.Minute
	res, err := s.prom.QueryRangeSeries(ctx, q, now.Add(-window), now, step)
	if err != nil || len(res) == 0 {
		return 0, false, err
	}
	var latest float64
	var at int64
	for ts, v := range res[0].Values {
		if !(v > limit) { // also NaN
			return v, false, nil
		}
		if ts > at {
			at, latest = ts, v
		}
	}
	want := int(window/step) * 4 / 5
	return latest, len(res[0].Values) >= want, nil
}
