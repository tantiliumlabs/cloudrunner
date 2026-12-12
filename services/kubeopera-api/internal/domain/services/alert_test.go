package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// alertRepoFake keeps rules, channels and alerts in memory.
type alertRepoFake struct {
	ports.AlertRepository
	rules    []models.AlertRule
	channels []models.AlertChannel
	events   []*models.AlertEvent
	notified []string // "firing" and "resolved", in order
	due      []models.AlertDelivery
	retried  []time.Time
	sendErrs []string
	testOK   bool
	defaults map[string]bool
}

func (f *alertRepoFake) ApplyAlertDefaults(_ context.Context, cs string, rules []models.AlertRule) (bool, error) {
	if f.defaults[cs] {
		return false, nil
	}
	f.defaults[cs] = true
	f.rules = append(f.rules, rules...)
	return true, nil
}
func (f *alertRepoFake) ListAllAlertRules(context.Context) ([]models.AlertRule, error) {
	return f.rules, nil
}
func (f *alertRepoFake) ListAlertRules(context.Context, string, string) ([]models.AlertRule, error) {
	return f.rules, nil
}
func (f *alertRepoFake) CreateAlertRule(_ context.Context, r *models.AlertRule) error {
	f.rules = append(f.rules, *r)
	return nil
}
func (f *alertRepoFake) ListAlertChannels(context.Context, string, string) ([]models.AlertChannel, error) {
	return f.channels, nil
}
func (f *alertRepoFake) CreateAlertChannel(_ context.Context, c *models.AlertChannel) error {
	f.channels = append(f.channels, *c)
	return nil
}
func (f *alertRepoFake) GetAlertChannel(_ context.Context, tenantID, id string) (*models.AlertChannel, error) {
	for _, c := range f.channels {
		if c.ID == id && c.TenantID == tenantID {
			return &c, nil
		}
	}
	return nil, ports.ErrAlertNotFound
}
func (f *alertRepoFake) ClaimAlertChannelTest(context.Context, string, time.Time, time.Time) (bool, error) {
	return f.testOK, nil
}
func (f *alertRepoFake) RecordAlertChannelSend(_ context.Context, _ string, _ time.Time, msg string) error {
	f.sendErrs = append(f.sendErrs, msg)
	return nil
}
func (f *alertRepoFake) ListOpenAlerts(context.Context) ([]models.AlertEvent, error) {
	var out []models.AlertEvent
	for _, e := range f.events {
		if e.ResolvedAt == nil {
			out = append(out, *e)
		}
	}
	return out, nil
}
func (f *alertRepoFake) OpenAlert(_ context.Context, e *models.AlertEvent) (bool, error) {
	f.events = append(f.events, e)
	f.notified = append(f.notified, "firing")
	return true, nil
}
func (f *alertRepoFake) SetAlertOKSince(_ context.Context, id string, at *time.Time) error {
	for _, e := range f.events {
		if e.ID == id {
			e.OKSince = at
		}
	}
	return nil
}
func (f *alertRepoFake) ResolveAlert(_ context.Context, id string, at time.Time, notify bool) (bool, error) {
	for _, e := range f.events {
		if e.ID == id {
			e.ResolvedAt = &at
		}
	}
	if notify {
		f.notified = append(f.notified, "resolved")
	}
	return true, nil
}
func (f *alertRepoFake) ClaimAlertDeliveries(context.Context, time.Time, time.Time, int) ([]models.AlertDelivery, error) {
	due := f.due
	f.due = nil
	return due, nil
}
func (f *alertRepoFake) RetryAlertDelivery(_ context.Context, _ *models.AlertDelivery, next, _ time.Time) error {
	f.retried = append(f.retried, next)
	return nil
}

type alertApps struct {
	ports.AppRepository
	list []*models.App
	err  error
}

func (f *alertApps) FindAll(context.Context, ports.AppFilter) ([]*models.App, int, error) {
	return f.list, len(f.list), f.err
}
func (f *alertApps) FindByID(_ context.Context, id, tenantID string) (*models.App, error) {
	for _, a := range f.list {
		if a.ID == id && a.TenantID == tenantID {
			return a, nil
		}
	}
	return nil, errors.New("not found")
}

type alertPods struct{ ports.HostPodLister }

func (alertPods) VClusterNamespaces(context.Context, string) ([]ports.VClusterNamespace, error) {
	return []ports.VClusterNamespace{{HostNamespace: "vc-shop", CRName: "cr1"}}, nil
}

type alertUptime struct{ checks, up int }

func (f *alertUptime) UptimeCounts(context.Context, string, time.Time, time.Time) (int, int, error) {
	return f.checks, f.up, nil
}

// alertProm answers by the longest matching part of the query.
type alertProm struct {
	vector  map[string]float64
	series  map[int64]float64
	queries []string
	err     error
}

func (f *alertProm) QueryVector(_ context.Context, q string, _ time.Time) ([]ports.VectorSample, error) {
	f.queries = append(f.queries, q)
	best := ""
	for part := range f.vector {
		if strings.Contains(q, part) && len(part) > len(best) {
			best = part
		}
	}
	if f.err != nil || best == "" {
		return nil, f.err
	}
	return []ports.VectorSample{{Value: f.vector[best]}}, nil
}
func (f *alertProm) QueryRangeSeries(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]ports.RangeSeries, error) {
	f.queries = append(f.queries, q)
	if f.series == nil {
		return nil, f.err
	}
	return []ports.RangeSeries{{Values: f.series}}, f.err
}

type alertSignals struct{ got []*models.AppSignal }

func (f *alertSignals) PublishSignal(_ context.Context, s *models.AppSignal) {
	f.got = append(f.got, s)
}

type plainBox struct{}

func (plainBox) Seal(p []byte, id string) ([]byte, error) { return append([]byte(id+":"), p...), nil }
func (plainBox) Open(s []byte, id string) ([]byte, error) {
	rest, ok := strings.CutPrefix(string(s), id+":")
	if !ok {
		return nil, errors.New("wrong row")
	}
	return []byte(rest), nil
}

type hookFake struct {
	url     string
	headers map[string]string
	body    []byte
	err     error
}

func (f *hookFake) CheckURL(u string) error {
	if !strings.HasPrefix(u, "https://") {
		return ports.ErrWebhookAddress
	}
	return nil
}
func (f *hookFake) Post(_ context.Context, u string, h map[string]string, b []byte) error {
	f.url, f.headers, f.body = u, h, b
	return f.err
}

type alertRig struct {
	svc     *AlertService
	repo    *alertRepoFake
	apps    *alertApps
	uptime  *alertUptime
	prom    *alertProm
	signals *alertSignals
	hooks   *hookFake
	now     time.Time
}

func newAlertRig() *alertRig {
	r := &alertRig{
		repo: &alertRepoFake{defaults: map[string]bool{"cs1": true}, testOK: true},
		apps: &alertApps{list: []*models.App{{ID: "a1", Name: "shop", TenantID: "t1", CloudSpaceID: "cs1", Namespace: "shop",
			TenantCRName: "cr1", Status: models.AppStatusRunning}}},
		uptime: &alertUptime{checks: 5, up: 5}, prom: &alertProm{vector: map[string]float64{}}, signals: &alertSignals{},
		hooks: &hookFake{}, now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	}
	r.svc = NewAlertService(r.repo, r.apps, alertPods{}, r.uptime, zap.NewNop()).WithMetrics(r.prom).WithSignals(r.signals).
		WithEmail(&fakeEmail{}, "https://app.example/home").WithWebhooks(r.hooks, plainBox{})
	r.svc.now = func() time.Time { return r.now }
	return r
}

func (r *alertRig) rule(id, app string, kind models.AlertKind, limit float64) *models.AlertRule {
	r.repo.rules = append(r.repo.rules, models.AlertRule{ID: id, TenantID: "t1", CloudSpaceID: "cs1", AppID: app, Kind: kind,
		Threshold: limit, WindowMinutes: 5, Severity: models.AlertCritical, Enabled: true})
	return &r.repo.rules[len(r.repo.rules)-1]
}

func (r *alertRig) tick(after time.Duration) {
	r.now = r.now.Add(after)
	r.svc.EvaluateOnce(context.Background())
}

func TestAlertFiresOnceAndClearsAfterStayingWell(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertAppDown, 0)
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatal("fired for a working app")
	}
	r.uptime.up = 0
	r.tick(time.Minute)
	r.tick(time.Minute)
	if len(r.repo.events) != 1 || r.repo.events[0].Summary != "shop hasn't answered at its address for 5 minutes." {
		t.Fatalf("events: %+v", r.repo.events)
	}
	if len(r.signals.got) != 1 || r.signals.got[0].Kind != "alert_app_down" || r.signals.got[0].Severity != "critical" || r.signals.got[0].HostNamespace != "vc-shop" {
		t.Fatalf("signals: %+v", r.signals.got)
	}
	// Well for 3 minutes, bad again: the same alert.
	r.uptime.up = 5
	r.tick(time.Minute)
	r.tick(3 * time.Minute)
	r.uptime.up = 0
	r.tick(time.Minute)
	if r.repo.events[0].OKSince != nil || len(r.repo.events) != 1 {
		t.Fatalf("flapping: %+v", r.repo.events)
	}
	r.uptime.up = 5
	r.tick(time.Minute)
	r.tick(4 * time.Minute)
	if r.repo.events[0].ResolvedAt != nil {
		t.Fatal("over too soon")
	}
	r.tick(time.Minute)
	if r.repo.events[0].ResolvedAt == nil || strings.Join(r.repo.notified, ",") != "firing,resolved" {
		t.Fatalf("not over: %+v %v", r.repo.events[0], r.repo.notified)
	}
	if last := r.signals.got[len(r.signals.got)-1]; last.Kind != models.SignalRecovered {
		t.Fatalf("last signal: %+v", last)
	}
}

func TestAlertNeedsEnoughChecks(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertAppDown, 0)
	r.uptime.checks, r.uptime.up = 2, 0
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatal("fired on two checks")
	}
}

func TestWarningOpensNoIncident(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertAppDown, 0).Severity = models.AlertWarning
	r.uptime.up = 0
	r.tick(0)
	if len(r.repo.events) != 1 || len(r.signals.got) != 0 {
		t.Fatalf("events %d signals %d", len(r.repo.events), len(r.signals.got))
	}
}

func TestAppsOwnRuleReplacesTheCloudspaces(t *testing.T) {
	r := newAlertRig()
	r.rule("all", "", models.AlertAppDown, 0)
	r.rule("own", "a1", models.AlertAppDown, 0).Enabled = false
	r.uptime.up = 0
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatal("an app that turned the rule off was alerted")
	}
}

func TestAnotherTenantsRuleIsIgnored(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertAppDown, 0).TenantID = "t2"
	r.uptime.up = 0
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatal("fired")
	}
}

func TestStoppedAppClosesItsAlertQuietly(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertAppDown, 0)
	r.uptime.up = 0
	r.tick(0)
	r.apps.list[0].Status = models.AppStatusStopped
	r.tick(time.Minute)
	if r.repo.events[0].ResolvedAt == nil || len(r.repo.notified) != 1 {
		t.Fatalf("%+v %v", r.repo.events[0], r.repo.notified)
	}
	// But not being able to list apps closes nothing.
	r.repo.events[0].ResolvedAt = nil
	r.apps.err = errors.New("db down")
	r.tick(time.Minute)
	if r.repo.events[0].ResolvedAt != nil {
		t.Fatal("closed while apps couldn't be listed")
	}
}

func TestDefaultsOncePerCloudspace(t *testing.T) {
	r := newAlertRig()
	r.repo.defaults = map[string]bool{}
	r.tick(0)
	r.tick(time.Minute)
	if len(r.repo.rules) != 2 {
		t.Fatalf("rules: %+v", r.repo.rules)
	}
	for i := range r.repo.rules {
		if err := validateAlertRule(&r.repo.rules[i]); err != nil || r.repo.rules[i].TenantID != "t1" {
			t.Errorf("%+v: %v", r.repo.rules[i], err)
		}
	}
}

func TestRequestRules(t *testing.T) {
	const total, failed = "nginx_ingress_controller_requests", `-x-shop-x-.+",status=~"5.."}[300s]))`
	cases := []struct {
		name          string
		kind          models.AlertKind
		limit         float64
		total, failed float64
		p95           float64
		want          bool
	}{
		{"over", models.AlertErrorRate, 5, 100, 6, 0, true},
		{"at the limit", models.AlertErrorRate, 5, 100, 5, 0, false},
		{"too few requests", models.AlertErrorRate, 5, 9, 9, 0, false},
		{"slow", models.AlertLatencyP95, 500, 100, 0, 800, true},
		{"fast", models.AlertLatencyP95, 500, 100, 0, 400, false},
		{"slow but few", models.AlertLatencyP95, 500, 3, 0, 800, false},
	}
	for _, c := range cases {
		r := newAlertRig()
		r.rule("r1", "", c.kind, c.limit)
		r.prom.vector = map[string]float64{total: c.total, failed: c.failed, "histogram_quantile(0.95, sum by (le)": c.p95}
		r.tick(0)
		if got := len(r.repo.events) == 1; got != c.want {
			t.Errorf("%s: fired %v", c.name, got)
		}
		for _, q := range r.prom.queries {
			if !strings.Contains(q, `exported_namespace=~"^(?:vc-shop)$",ingress=~".+-x-shop-x-.+"`) {
				t.Errorf("%s: not pinned: %s", c.name, q)
			}
		}
	}
}

func TestResourceRules(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Unix()
	full := map[int64]float64{now - 240: 95, now - 180: 96, now - 120: 97, now - 60: 98, now: 99}
	dip := map[int64]float64{now - 240: 95, now - 180: 96, now - 120: 50, now - 60: 98, now: 99}
	for _, c := range []struct {
		name   string
		series map[int64]float64
		want   bool
	}{{"all above", full, true}, {"dipped", dip, false}, {"just started", map[int64]float64{now: 99}, false}, {"no limit set", nil, false}} {
		r := newAlertRig()
		r.rule("r1", "", models.AlertMemory, 90)
		r.prom.series = c.series
		r.tick(0)
		if got := len(r.repo.events) == 1; got != c.want {
			t.Errorf("%s: fired %v", c.name, got)
		}
		if c.want && !strings.Contains(r.repo.events[0].Summary, "now at 99%") {
			t.Errorf("summary: %s", r.repo.events[0].Summary)
		}
		for _, q := range r.prom.queries {
			if strings.Count(q, `namespace=~"^(?:vc-shop)$",pod=~".+-x-shop-x-.+"`) != 2 {
				t.Errorf("not pinned: %s", q)
			}
		}
	}
}

func TestAnAlertStaysOpenWhileMetricsAreDown(t *testing.T) {
	r := newAlertRig()
	r.rule("r1", "", models.AlertRestarts, 3)
	r.prom.vector["restarts_total"] = 3.2
	r.tick(0)
	if len(r.repo.events) != 1 || r.repo.events[0].Value != 3 {
		t.Fatalf("%+v", r.repo.events)
	}
	r.prom.err = errors.New("down")
	r.tick(time.Hour)
	r.tick(time.Hour)
	if e := r.repo.events[0]; e.ResolvedAt != nil || e.OKSince != nil {
		t.Fatalf("%+v", e)
	}
}

func TestRuleValidation(t *testing.T) {
	r, ctx := newAlertRig(), context.Background()
	f := func(v float64) *float64 { return &v }
	for _, in := range []AlertRuleInput{
		{Kind: "nonsense", WindowMinutes: 5, Severity: "critical"},
		{Kind: models.AlertErrorRate, WindowMinutes: 5, Severity: "critical"},
		{Kind: models.AlertErrorRate, Threshold: f(101), WindowMinutes: 5, Severity: "critical"},
		{Kind: models.AlertErrorRate, Threshold: f(5), WindowMinutes: 7, Severity: "critical"},
		{Kind: models.AlertErrorRate, Threshold: f(5), WindowMinutes: 5, Severity: "panic"},
	} {
		if _, err := r.svc.CreateRule(ctx, "t1", "cs1", "u1", in); !errors.Is(err, ErrAlertInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	ok := AlertRuleInput{Kind: models.AlertErrorRate, Threshold: f(5), WindowMinutes: 5, Severity: "critical"}
	if _, err := r.svc.CreateRule(ctx, "", "cs1", "u1", ok); !errors.Is(err, ErrAlertInvalid) {
		t.Errorf("no tenant: %v", err)
	}
	ok.AppID = "a1"
	if _, err := r.svc.CreateRule(ctx, "t2", "cs1", "u1", ok); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("another tenant's app: %v", err)
	}
	if _, err := r.svc.CreateRule(ctx, "t1", "cs2", "u1", ok); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("another cloudspace's app: %v", err)
	}
	if rule, err := r.svc.CreateRule(ctx, "t1", "cs1", "u1", ok); err != nil || rule.AppName != "shop" {
		t.Errorf("%+v %v", rule, err)
	}
}

func TestChannels(t *testing.T) {
	r, ctx := newAlertRig(), context.Background()
	for _, in := range []AlertChannelInput{
		{Kind: "pager"},
		{Kind: models.AlertChannelWebhook, URL: "http://example.com"},
		{Kind: models.AlertChannelSlack, URL: "https://example.com/services/T/B/x"},
		{Kind: models.AlertChannelSlack, URL: "https://hooks.slack.com.evil.example/services/x"},
	} {
		if _, err := r.svc.CreateChannel(ctx, "t1", "cs1", "u1", "me@x.io", in); !errors.Is(err, ErrAlertInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	// Email only ever goes to the caller.
	c, err := r.svc.CreateChannel(ctx, "t1", "cs1", "u1", "me@x.io", AlertChannelInput{Kind: models.AlertChannelEmail, URL: "you@x.io", Name: "you@x.io"})
	if err != nil || c.Target != "me@x.io" {
		t.Fatalf("%+v %v", c, err)
	}

	hook, err := r.svc.CreateChannel(ctx, "t1", "cs1", "u1", "me@x.io", AlertChannelInput{Kind: models.AlertChannelWebhook, URL: "https://ops.example/hook?token=abc"})
	if err != nil || !strings.HasPrefix(hook.SigningKey, "whsec_") {
		t.Fatalf("%+v %v", hook, err)
	}
	list, _ := r.svc.ListChannels(ctx, "t1", "cs1")
	shown, _ := json.Marshal(list)
	if s := string(shown); strings.Contains(s, "token=abc") || strings.Contains(s, hook.SigningKey) || !strings.Contains(s, "ops.example") {
		t.Fatalf("list shows a secret: %s", s)
	}
	if err := r.svc.TestChannel(ctx, "t1", "cs1", hook.ID); err != nil {
		t.Fatal(err)
	}
	if r.hooks.url != "https://ops.example/hook?token=abc" || r.hooks.headers["X-Tantilium-Signature"] != signWebhook(hook.SigningKey, r.now, r.hooks.body) {
		t.Fatalf("sent %s %v", r.hooks.url, r.hooks.headers)
	}
	if err := r.svc.TestChannel(ctx, "t1", "cs2", hook.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Errorf("another cloudspace tested it: %v", err)
	}
	r.hooks.err = errors.New("the address answered with status 500")
	if err := r.svc.TestChannel(ctx, "t1", "cs1", hook.ID); !errors.Is(err, ErrAlertTestFailed) || !strings.Contains(err.Error(), "500") {
		t.Errorf("failed test: %v", err)
	}
	r.repo.testOK = false
	if err := r.svc.TestChannel(ctx, "t1", "cs1", hook.ID); !errors.Is(err, ErrAlertTestTooSoon) {
		t.Errorf("second test: %v", err)
	}

	r.svc.WithWebhooks(r.hooks, nil)
	if _, err := r.svc.CreateChannel(ctx, "t1", "cs1", "u1", "me@x.io", AlertChannelInput{Kind: models.AlertChannelWebhook, URL: "https://ops.example"}); !errors.Is(err, ErrAlertInvalid) {
		t.Errorf("a webhook with nowhere to encrypt it: %v", err)
	}
}

func TestSignature(t *testing.T) {
	// echo -n '1700000000.{}' | openssl dgst -sha256 -hmac key
	const want = "t=1700000000,v1=9d713ed406bb7076d4123f0dc2c39d2df5c654ed4b0cd56b52c8b4c940bd63ae"
	got := signWebhook("key", time.Unix(1700000000, 0), []byte("{}"))
	if got != want {
		t.Fatal(got)
	}
	if got == signWebhook("key2", time.Unix(1700000000, 0), []byte("{}")) || got == signWebhook("key", time.Unix(1700000001, 0), []byte("{}")) {
		t.Fatal("the key and time must both count")
	}
}

func TestSlackTextIsEscaped(t *testing.T) {
	r := newAlertRig()
	sealed, _ := plainBox{}.Seal([]byte(`{"url":"https://hooks.slack.com/services/x"}`), "c1")
	c := &models.AlertChannel{ID: "c1", Kind: models.AlertChannelSlack, Sealed: sealed}
	if err := r.svc.send(context.Background(), c, alertMessage{Title: "<!channel> & co", Summary: "x", URL: r.svc.alertsURL()}); err != nil {
		t.Fatal(err)
	}
	var got struct{ Text string }
	_ = json.Unmarshal(r.hooks.body, &got)
	if got.Text != "*&lt;!channel&gt; &amp; co*\nx\n<https://app.example/monitoring/alerts|See your alerts>" {
		t.Fatalf("%q", got.Text)
	}
}

func TestDeliveryRetries(t *testing.T) {
	r, ctx := newAlertRig(), context.Background()
	sealed, _ := plainBox{}.Seal([]byte(`{"url":"https://ops.example"}`), "c1")
	d := models.AlertDelivery{Type: models.AlertFiring, Attempts: 1, CreatedAt: r.now,
		Event: models.AlertEvent{ID: "e1", AppName: "shop", Kind: models.AlertCPU, StartedAt: r.now}, Channel: models.AlertChannel{ID: "c1", Kind: models.AlertChannelWebhook, Sealed: sealed, Enabled: true}}
	run := func(d models.AlertDelivery) time.Time {
		r.repo.due = []models.AlertDelivery{d}
		if n := r.svc.DeliverOnce(ctx); n != 1 {
			t.Fatalf("took %d", n)
		}
		return r.repo.retried[len(r.repo.retried)-1]
	}
	if next := run(d); !next.IsZero() || !strings.Contains(string(r.hooks.body), `"type":"alert.firing"`) {
		t.Fatalf("sent, but due again at %v; body %s", next, r.hooks.body)
	}
	r.hooks.err = errors.New("no")
	if next := run(d); !next.Equal(r.now.Add(time.Minute)) {
		t.Fatalf("first retry at %v", next)
	}
	d.Attempts = len(alertBackoff) + 1
	if next := run(d); !next.IsZero() {
		t.Fatalf("still trying after %d: %v", d.Attempts, next)
	}
	if fmt.Sprint(r.repo.sendErrs) != "[ no no]" {
		t.Fatalf("recorded %q", r.repo.sendErrs)
	}
	// Old news, and a channel turned off: dropped without sending.
	r.hooks.body = nil
	old := d
	old.CreatedAt = r.now.Add(-7 * time.Hour)
	run(old)
	off := d
	off.Channel.Enabled = false
	run(off)
	if r.hooks.body != nil {
		t.Fatal("sent anyway")
	}
}
