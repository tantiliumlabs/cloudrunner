package services

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

var (
	ErrAlertNotFound   = ports.ErrAlertNotFound
	ErrAlertRuleExists = ports.ErrAlertRuleExists
	// ErrAlertInvalid wraps a request the caller must fix.
	ErrAlertInvalid = errors.New("invalid alert setting")
	// ErrAlertTestTooSoon limits test messages.
	ErrAlertTestTooSoon = errors.New("wait a few seconds before sending another test")
	// ErrAlertTestFailed wraps why a test message wasn't delivered.
	ErrAlertTestFailed = errors.New("the test wasn't delivered")
)

const (
	alertMaxRules    = 100
	alertMaxChannels = 10
	alertMaxName     = 60
	alertListLimit   = 100
	alertTestEvery   = 15 * time.Second
)

var alertWindows = []int{5, 10, 15, 30, 60}

// alertThresholds are the limits a tenant may set, by kind.
var alertThresholds = map[models.AlertKind]struct{ min, max float64 }{
	models.AlertAppDown:    {0, 0},
	models.AlertErrorRate:  {0.1, 99},
	models.AlertLatencyP95: {10, 60000},
	models.AlertCPU:        {1, 100},
	models.AlertMemory:     {1, 100},
	models.AlertRestarts:   {1, 100},
	// Minutes ahead.
	models.AlertMemoryForecast: {5, 240},
}

// AlertRuleInput is what a tenant sets on a rule. An empty AppID covers
// every app in the cloudspace.
type AlertRuleInput struct {
	AppID         string           `json:"app_id"`
	Kind          models.AlertKind `json:"kind"`
	Threshold     *float64         `json:"threshold"`
	WindowMinutes int              `json:"window_minutes"`
	Severity      string           `json:"severity"`
	Enabled       *bool            `json:"enabled"`
}

// AlertChannelInput is what a tenant sets on a channel. An email channel
// always goes to the caller's own address.
type AlertChannelInput struct {
	Kind         models.AlertChannelKind `json:"kind"`
	Name         string                  `json:"name"`
	URL          string                  `json:"url"`
	CriticalOnly *bool                   `json:"critical_only"`
	Enabled      *bool                   `json:"enabled"`
}

// NewAlertChannel is a channel just created. SigningKey is shown only now.
type NewAlertChannel struct {
	models.AlertChannel
	SigningKey string `json:"signing_key,omitempty"`
}

// AlertRuleList is a cloudspace's rules.
type AlertRuleList struct {
	Rules []models.AlertRule `json:"rules"`
	// Metrics is false without Prometheus: only app_down is checked.
	Metrics bool `json:"metrics"`
}

// AlertChannelList is a cloudspace's channels and the kinds it can add.
type AlertChannelList struct {
	Channels []models.AlertChannel     `json:"channels"`
	Kinds    []models.AlertChannelKind `json:"kinds"`
}

// AlertList is a cloudspace's alerts: open ones first, then the latest.
type AlertList struct {
	Alerts []models.AlertEvent `json:"alerts"`
}

// AlertService keeps tenant alert rules and channels, checks the rules every
// minute and sends what fires. Tenants choose a kind and a limit; the queries
// behind them are built here with the app's namespaces pinned.
type AlertService struct {
	repo    ports.AlertRepository
	apps    ports.AppRepository
	pods    ports.HostPodLister
	uptime  ports.UptimeCounter
	logger  *zap.Logger
	prom    ports.MetricsSeriesQuerier // nil: only app_down is checked
	signals ports.AppSignalPublisher   // nil: no incidents
	email   ports.EmailSender          // nil: no email channels
	hooks   ports.WebhookPoster        // nil with box: no Slack or webhooks
	box     ports.SecretBox
	appURL  string
	now     func() time.Time

	defaulted map[string]bool // cloudspaces known to have had their defaults
}

func NewAlertService(repo ports.AlertRepository, apps ports.AppRepository, pods ports.HostPodLister, uptime ports.UptimeCounter, logger *zap.Logger) *AlertService {
	return &AlertService{repo: repo, apps: apps, pods: pods, uptime: uptime, logger: logger, now: time.Now, defaulted: map[string]bool{}}
}

// WithMetrics adds the kinds of rule that need Prometheus.
func (s *AlertService) WithMetrics(prom ports.MetricsSeriesQuerier) *AlertService {
	s.prom = prom
	return s
}

// WithSignals opens incidents for critical alerts.
func (s *AlertService) WithSignals(signals ports.AppSignalPublisher) *AlertService {
	s.signals = signals
	return s
}

// WithEmail adds email channels. appURL is linked from messages.
func (s *AlertService) WithEmail(email ports.EmailSender, appURL string) *AlertService {
	s.email, s.appURL = email, appURL
	return s
}

// WithWebhooks adds Slack and webhook channels. Their URLs are secrets, so
// they need somewhere to be encrypted.
func (s *AlertService) WithWebhooks(hooks ports.WebhookPoster, box ports.SecretBox) *AlertService {
	s.hooks, s.box = hooks, box
	return s
}

func (s *AlertService) channelKinds() []models.AlertChannelKind {
	kinds := []models.AlertChannelKind{}
	if s.email != nil {
		kinds = append(kinds, models.AlertChannelEmail)
	}
	if s.hooks != nil && s.box != nil {
		kinds = append(kinds, models.AlertChannelSlack, models.AlertChannelWebhook)
	}
	return kinds
}

func invalidAlert(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", ErrAlertInvalid, fmt.Sprintf(format, args...))
}

// ---- rules ------------------------------------------------------------------

func validateAlertRule(r *models.AlertRule) error {
	limits, ok := alertThresholds[r.Kind]
	if !ok {
		return invalidAlert("unknown kind")
	}
	if r.Kind == models.AlertAppDown {
		r.Threshold = 0
	}
	switch {
	case r.Threshold < limits.min || r.Threshold > limits.max:
		return invalidAlert("the limit must be from %g to %g", limits.min, limits.max)
	case !slices.Contains(alertWindows, r.WindowMinutes):
		return invalidAlert("the period must be 5, 10, 15, 30 or 60 minutes")
	case r.Severity != models.AlertWarning && r.Severity != models.AlertCritical:
		return invalidAlert("severity must be warning or critical")
	}
	return nil
}

// ListRules returns a cloudspace's rules. As with every method here, the
// caller must already have checked that the cloudspace is the tenant's.
func (s *AlertService) ListRules(ctx context.Context, tenantID, cloudSpaceID string) (*AlertRuleList, error) {
	rules, err := s.repo.ListAlertRules(ctx, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	if rules == nil {
		rules = []models.AlertRule{}
	}
	return &AlertRuleList{Rules: rules, Metrics: s.prom != nil}, nil
}

func (s *AlertService) CreateRule(ctx context.Context, tenantID, cloudSpaceID, userID string, in AlertRuleInput) (*models.AlertRule, error) {
	if tenantID == "" {
		return nil, invalidAlert("alerts are for tenant accounts")
	}
	now := s.now().UTC()
	r := &models.AlertRule{
		ID: uuid.NewString(), TenantID: tenantID, CloudSpaceID: cloudSpaceID, Kind: in.Kind, WindowMinutes: in.WindowMinutes,
		Severity: in.Severity, Enabled: in.Enabled == nil || *in.Enabled, CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if in.Threshold != nil {
		r.Threshold = *in.Threshold
	}
	if in.AppID != "" {
		app, err := s.apps.FindByID(ctx, in.AppID, tenantID)
		if err != nil || app == nil || app.CloudSpaceID != cloudSpaceID {
			return nil, ErrUnknownApp
		}
		r.AppID, r.AppName = app.ID, app.Name
	}
	if err := validateAlertRule(r); err != nil {
		return nil, err
	}
	rules, err := s.repo.ListAlertRules(ctx, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	if len(rules) >= alertMaxRules {
		return nil, invalidAlert("a cloudspace can have up to %d rules", alertMaxRules)
	}
	if err := s.repo.CreateAlertRule(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

// UpdateRule changes the limit, period, severity or enabled. The app and
// kind stay as they were.
func (s *AlertService) UpdateRule(ctx context.Context, tenantID, cloudSpaceID, id string, in AlertRuleInput) (*models.AlertRule, error) {
	r, err := s.rule(ctx, tenantID, cloudSpaceID, id)
	if err != nil {
		return nil, err
	}
	if in.Threshold != nil {
		r.Threshold = *in.Threshold
	}
	if in.WindowMinutes != 0 {
		r.WindowMinutes = in.WindowMinutes
	}
	if in.Severity != "" {
		r.Severity = in.Severity
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	if err := validateAlertRule(r); err != nil {
		return nil, err
	}
	r.UpdatedAt = s.now().UTC()
	if err := s.repo.UpdateAlertRule(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *AlertService) DeleteRule(ctx context.Context, tenantID, cloudSpaceID, id string) error {
	if _, err := s.rule(ctx, tenantID, cloudSpaceID, id); err != nil {
		return err
	}
	return s.repo.DeleteAlertRule(ctx, tenantID, id)
}

func (s *AlertService) rule(ctx context.Context, tenantID, cloudSpaceID, id string) (*models.AlertRule, error) {
	r, err := s.repo.GetAlertRule(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if r.CloudSpaceID != cloudSpaceID {
		return nil, ErrAlertNotFound
	}
	return r, nil
}

// ListAlerts returns a cloudspace's open and recent alerts.
func (s *AlertService) ListAlerts(ctx context.Context, tenantID, cloudSpaceID string) (*AlertList, error) {
	alerts, err := s.repo.ListAlerts(ctx, tenantID, cloudSpaceID, alertListLimit)
	if err != nil {
		return nil, err
	}
	if alerts == nil {
		alerts = []models.AlertEvent{}
	}
	return &AlertList{Alerts: alerts}, nil
}

// ---- channels -----------------------------------------------------------------

func (s *AlertService) ListChannels(ctx context.Context, tenantID, cloudSpaceID string) (*AlertChannelList, error) {
	channels, err := s.repo.ListAlertChannels(ctx, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	if channels == nil {
		channels = []models.AlertChannel{}
	}
	return &AlertChannelList{Channels: channels, Kinds: s.channelKinds()}, nil
}

func (s *AlertService) CreateChannel(ctx context.Context, tenantID, cloudSpaceID, userID, userEmail string, in AlertChannelInput) (*NewAlertChannel, error) {
	if tenantID == "" {
		return nil, invalidAlert("alerts are for tenant accounts")
	}
	if !slices.Contains(s.channelKinds(), in.Kind) {
		return nil, invalidAlert("that kind of channel isn't available")
	}
	c := models.AlertChannel{
		ID: uuid.NewString(), TenantID: tenantID, CloudSpaceID: cloudSpaceID, Kind: in.Kind, Name: in.Name,
		CriticalOnly: in.CriticalOnly != nil && *in.CriticalOnly, Enabled: in.Enabled == nil || *in.Enabled,
		CreatedBy: userID, CreatedAt: s.now().UTC(),
	}
	var secret models.AlertChannelSecret
	if c.Kind == models.AlertChannelEmail {
		// Anyone else's address would let a tenant send mail to strangers
		// from the platform.
		if userEmail == "" {
			return nil, invalidAlert("your account has no email address")
		}
		c.Target = userEmail
	} else {
		secret.URL = strings.TrimSpace(in.URL)
		if err := s.hooks.CheckURL(secret.URL); err != nil {
			return nil, invalidAlert("%s", err)
		}
		u, err := url.Parse(secret.URL)
		if err != nil {
			return nil, invalidAlert("%s", ports.ErrWebhookAddress)
		}
		if c.Kind == models.AlertChannelSlack && (u.Host != "hooks.slack.com" || !strings.HasPrefix(u.Path, "/services/")) {
			return nil, invalidAlert("a Slack address starts with https://hooks.slack.com/services/")
		}
		c.Target = u.Host
		if c.Kind == models.AlertChannelWebhook {
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, err
			}
			secret.SigningKey = "whsec_" + base64.RawURLEncoding.EncodeToString(key)
		}
		plain, err := json.Marshal(secret)
		if err != nil {
			return nil, err
		}
		if c.Sealed, err = s.box.Seal(plain, c.ID); err != nil {
			return nil, err
		}
	}
	if err := validateAlertChannel(&c); err != nil {
		return nil, err
	}
	channels, err := s.repo.ListAlertChannels(ctx, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	if len(channels) >= alertMaxChannels {
		return nil, invalidAlert("a cloudspace can have up to %d channels", alertMaxChannels)
	}
	if err := s.repo.CreateAlertChannel(ctx, &c); err != nil {
		return nil, err
	}
	return &NewAlertChannel{AlertChannel: c, SigningKey: secret.SigningKey}, nil
}

func validateAlertChannel(c *models.AlertChannel) error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = c.Target
	}
	if !utf8.ValidString(c.Name) || utf8.RuneCountInString(c.Name) > alertMaxName {
		return invalidAlert("the name must be at most %d characters", alertMaxName)
	}
	return nil
}

// UpdateChannel changes the name, critical_only or enabled. To change where
// it goes, add another.
func (s *AlertService) UpdateChannel(ctx context.Context, tenantID, cloudSpaceID, id string, in AlertChannelInput) (*models.AlertChannel, error) {
	c, err := s.channel(ctx, tenantID, cloudSpaceID, id)
	if err != nil {
		return nil, err
	}
	if in.Name != "" {
		c.Name = in.Name
	}
	if in.CriticalOnly != nil {
		c.CriticalOnly = *in.CriticalOnly
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	if err := validateAlertChannel(c); err != nil {
		return nil, err
	}
	if err := s.repo.UpdateAlertChannel(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (s *AlertService) DeleteChannel(ctx context.Context, tenantID, cloudSpaceID, id string) error {
	if _, err := s.channel(ctx, tenantID, cloudSpaceID, id); err != nil {
		return err
	}
	return s.repo.DeleteAlertChannel(ctx, tenantID, id)
}

// TestChannel sends a test message and waits for the result.
func (s *AlertService) TestChannel(ctx context.Context, tenantID, cloudSpaceID, id string) error {
	c, err := s.channel(ctx, tenantID, cloudSpaceID, id)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	ok, err := s.repo.ClaimAlertChannelTest(ctx, id, now, now.Add(-alertTestEvery))
	if err != nil {
		return err
	}
	if !ok {
		return ErrAlertTestTooSoon
	}
	sendErr := s.send(ctx, c, testAlertMessage(c, now, s.alertsURL()))
	s.recordSend(ctx, c, sendErr)
	if sendErr != nil {
		return fmt.Errorf("%w: %s", ErrAlertTestFailed, sendErr)
	}
	return nil
}

func (s *AlertService) channel(ctx context.Context, tenantID, cloudSpaceID, id string) (*models.AlertChannel, error) {
	c, err := s.repo.GetAlertChannel(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if c.CloudSpaceID != cloudSpaceID {
		return nil, ErrAlertNotFound
	}
	return c, nil
}
