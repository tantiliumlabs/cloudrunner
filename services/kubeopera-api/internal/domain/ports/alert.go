package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

var (
	ErrAlertNotFound   = errors.New("alert rule or channel not found")
	ErrAlertRuleExists = errors.New("there is already a rule of that kind here")
)

// AlertRepository stores alert rules, channels, alerts and unsent messages.
type AlertRepository interface {
	CreateAlertRule(ctx context.Context, r *models.AlertRule) error
	UpdateAlertRule(ctx context.Context, r *models.AlertRule) error
	DeleteAlertRule(ctx context.Context, tenantID, id string) error
	GetAlertRule(ctx context.Context, tenantID, id string) (*models.AlertRule, error)
	ListAlertRules(ctx context.Context, tenantID, cloudSpaceID string) ([]models.AlertRule, error)
	// ListAllAlertRules is every rule on the platform, for the evaluator.
	ListAllAlertRules(ctx context.Context) ([]models.AlertRule, error)
	// ApplyAlertDefaults adds rules the first time it's called for a
	// cloudspace, and reports whether it did.
	ApplyAlertDefaults(ctx context.Context, cloudSpaceID string, rules []models.AlertRule) (bool, error)

	CreateAlertChannel(ctx context.Context, c *models.AlertChannel) error
	UpdateAlertChannel(ctx context.Context, c *models.AlertChannel) error
	DeleteAlertChannel(ctx context.Context, tenantID, id string) error
	GetAlertChannel(ctx context.Context, tenantID, id string) (*models.AlertChannel, error)
	ListAlertChannels(ctx context.Context, tenantID, cloudSpaceID string) ([]models.AlertChannel, error)
	// ClaimAlertChannelTest records a test and reports whether the last one
	// was before notSince.
	ClaimAlertChannelTest(ctx context.Context, id string, now, notSince time.Time) (bool, error)
	RecordAlertChannelSend(ctx context.Context, id string, at time.Time, sendErr string) error

	// OpenAlert records a firing alert with its messages, and reports
	// whether it's new.
	OpenAlert(ctx context.Context, e *models.AlertEvent) (bool, error)
	SetAlertOKSince(ctx context.Context, id string, at *time.Time) error
	// ResolveAlert closes an alert and reports whether this call did. With
	// notify, the channels told that it fired are told that it's over.
	ResolveAlert(ctx context.Context, id string, at time.Time, notify bool) (bool, error)
	ListOpenAlerts(ctx context.Context) ([]models.AlertEvent, error)
	// ListAlerts returns a cloudspace's open alerts, then its latest others.
	ListAlerts(ctx context.Context, tenantID, cloudSpaceID string, limit int) ([]models.AlertEvent, error)
	PruneAlerts(ctx context.Context, before time.Time) error

	// ClaimAlertDeliveries takes due messages. One that isn't finished by
	// retryAt is due again.
	ClaimAlertDeliveries(ctx context.Context, now, retryAt time.Time, limit int) ([]models.AlertDelivery, error)
	// RetryAlertDelivery sets when to try again; a zero time gives up or is done.
	RetryAlertDelivery(ctx context.Context, d *models.AlertDelivery, next, now time.Time) error
}

// SecretBox encrypts what's stored. id ties a value to the row it belongs to.
type SecretBox interface {
	Seal(plain []byte, id string) ([]byte, error)
	Open(sealed []byte, id string) ([]byte, error)
}

// ErrWebhookAddress is a URL the platform won't call.
var ErrWebhookAddress = errors.New("the address must be a public https:// URL")

// WebhookPoster sends JSON to addresses tenants choose, which must be public.
type WebhookPoster interface {
	CheckURL(rawURL string) error
	Post(ctx context.Context, rawURL string, headers map[string]string, body []byte) error
}
