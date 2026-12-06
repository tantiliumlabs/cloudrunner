package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

// Notifier sends incident alerts to external channels (Slack, PagerDuty, webhook).
type Notifier interface {
	Notify(ctx context.Context, inc *domain.Incident, message string) error
}
