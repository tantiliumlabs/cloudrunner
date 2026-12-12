package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

const (
	alertDeliveryBatch = 20
	// alertDeliveryLease is when an unfinished message is due again: well
	// past the longest a send can take.
	alertDeliveryLease   = 2 * time.Minute
	alertDeliveryTimeout = 15 * time.Second
	// alertDeliveryMaxAge: an alert that couldn't be sent for this long (the
	// platform was off overnight, say) is no longer news.
	alertDeliveryMaxAge = 6 * time.Hour
)

// alertBackoff is how long to wait after each failed attempt; then it gives up.
var alertBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// alertMessage is one message. Its JSON is the webhook body.
type alertMessage struct {
	Type         string           `json:"type"` // alert.firing, alert.resolved or alert.test
	ID           string           `json:"id"`
	CloudSpaceID string           `json:"cloud_space_id"`
	AppID        string           `json:"app_id,omitempty"`
	AppName      string           `json:"app_name,omitempty"`
	Kind         models.AlertKind `json:"kind,omitempty"`
	Severity     string           `json:"severity,omitempty"`
	Title        string           `json:"title"`
	Summary      string           `json:"summary"`
	Threshold    float64          `json:"threshold"`
	Value        float64          `json:"value"`
	StartedAt    *time.Time       `json:"started_at,omitempty"`
	ResolvedAt   *time.Time       `json:"resolved_at,omitempty"`
	URL          string           `json:"url,omitempty"`
}

func testAlertMessage(c *models.AlertChannel, now time.Time, link string) alertMessage {
	return alertMessage{
		Type: "alert.test", ID: "test-" + strconv.FormatInt(now.Unix(), 10), CloudSpaceID: c.CloudSpaceID,
		Title: "Test alert", Summary: "This is a test. Your alerts will arrive here.", URL: link,
	}
}

func eventMessage(deliveryType string, e *models.AlertEvent, link string) alertMessage {
	m := alertMessage{
		Type: "alert." + deliveryType, ID: e.ID, CloudSpaceID: e.CloudSpaceID, AppID: e.AppID, AppName: e.AppName,
		Kind: e.Kind, Severity: e.Severity, Title: alertTitle(e.Kind, e.AppName), Summary: e.Summary,
		Threshold: e.Threshold, Value: e.Value, StartedAt: &e.StartedAt, ResolvedAt: e.ResolvedAt, URL: link,
	}
	if deliveryType == models.AlertResolved {
		m.Title = "Back to normal: " + m.Title
		m.Summary = "This alert is over."
		if e.ResolvedAt != nil {
			m.Summary = fmt.Sprintf("This alert is over. It lasted %s.", alertDuration(e.ResolvedAt.Sub(e.StartedAt)))
		}
	}
	return m
}

func alertDuration(d time.Duration) string {
	mins := max(1, int(d.Round(time.Minute)/time.Minute))
	switch {
	case mins == 1:
		return "1 minute"
	case mins < 60:
		return fmt.Sprintf("%d minutes", mins)
	}
	return fmt.Sprintf("%d h %d min", mins/60, mins%60)
}

// appLink is a page of the tenant app. base may itself have a path.
func appLink(base, path string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + path
}

func (s *AlertService) alertsURL() string { return appLink(s.appURL, "/monitoring/alerts") }

// signWebhook is the X-Tantilium-Signature header: an HMAC of the time and
// the body, so a receiver can reject forged and replayed messages.
func signWebhook(key string, at time.Time, body []byte) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func (s *AlertService) send(ctx context.Context, c *models.AlertChannel, m alertMessage) error {
	ctx, cancel := context.WithTimeout(ctx, alertDeliveryTimeout)
	defer cancel()
	if c.Kind == models.AlertChannelEmail {
		if s.email == nil {
			return errors.New("email isn't available")
		}
		body := "Hi,\n\n" + m.Summary + "\n\n"
		if m.URL != "" {
			body += "See your alerts: " + m.URL + "\n\n"
		}
		body += "— Tantilium"
		if err := s.email.SendEmail(ctx, c.Target, m.Title, body, "app_alert"); err != nil {
			// The platform's own mail error isn't the tenant's to read.
			s.logger.Error("alerts: couldn't send an email", zap.String("channel_id", c.ID), zap.Error(err))
			return errors.New("couldn't send the email")
		}
		return nil
	}

	if s.hooks == nil || s.box == nil {
		return errors.New("this kind of channel isn't available")
	}
	plain, err := s.box.Open(c.Sealed, c.ID)
	var secret models.AlertChannelSecret
	if err == nil {
		err = json.Unmarshal(plain, &secret)
	}
	if err != nil {
		s.logger.Error("alerts: couldn't decrypt a channel", zap.String("channel_id", c.ID), zap.Error(err))
		return errors.New("the saved address can't be read; delete this channel and add it again")
	}
	if c.Kind == models.AlertChannelSlack {
		text := "*" + slackEscape.Replace(m.Title) + "*\n" + slackEscape.Replace(m.Summary)
		if m.URL != "" {
			text += "\n<" + m.URL + "|See your alerts>"
		}
		body, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			return err
		}
		return s.hooks.Post(ctx, secret.URL, nil, body)
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.hooks.Post(ctx, secret.URL, map[string]string{"X-Tantilium-Signature": signWebhook(secret.SigningKey, s.now(), body)}, body)
}

func (s *AlertService) recordSend(ctx context.Context, c *models.AlertChannel, sendErr error) {
	msg := ""
	if sendErr != nil {
		msg = sendErr.Error()
	}
	if err := s.repo.RecordAlertChannelSend(ctx, c.ID, s.now(), msg); err != nil {
		s.logger.Error("alerts: couldn't record a send", zap.String("channel_id", c.ID), zap.Error(err))
	}
}

// DeliverOnce sends the messages that are due, and reports how many it took.
func (s *AlertService) DeliverOnce(ctx context.Context) int {
	now := s.now().UTC()
	due, err := s.repo.ClaimAlertDeliveries(ctx, now, now.Add(alertDeliveryLease), alertDeliveryBatch)
	if err != nil {
		s.logger.Error("alerts: couldn't read unsent messages", zap.Error(err))
		return 0
	}
	var wg sync.WaitGroup
	for i := range due {
		wg.Add(1)
		go func(d *models.AlertDelivery) {
			defer wg.Done()
			s.deliver(ctx, d)
		}(&due[i])
	}
	wg.Wait()
	return len(due)
}

func (s *AlertService) deliver(ctx context.Context, d *models.AlertDelivery) {
	now := s.now().UTC()
	var next time.Time // zero: finished with
	if d.Channel.Enabled && now.Sub(d.CreatedAt) <= alertDeliveryMaxAge {
		err := s.send(ctx, &d.Channel, eventMessage(d.Type, &d.Event, s.alertsURL()))
		if ctx.Err() != nil {
			return // shutting down: the lease runs out and it's sent later
		}
		s.recordSend(ctx, &d.Channel, err)
		if err != nil && d.Attempts <= len(alertBackoff) {
			next = now.Add(alertBackoff[d.Attempts-1])
		}
	}
	if err := s.repo.RetryAlertDelivery(ctx, d, next, now); err != nil {
		s.logger.Error("alerts: couldn't update a message", zap.String("event_id", d.Event.ID), zap.Error(err))
	}
}
