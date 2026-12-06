package notification

import (
	"context"
	"errors"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// MultiNotifier fans out to all configured notifiers.
// A nil entry is silently skipped. A failed notifier does not prevent
// the others from being called; all errors are joined and returned.
type MultiNotifier struct {
	notifiers []ports.Notifier
}

// NewMultiNotifier returns a MultiNotifier containing only the non-nil entries.
// If no non-nil notifiers are provided it returns nil.
func NewMultiNotifier(notifiers ...ports.Notifier) ports.Notifier {
	var active []ports.Notifier
	for _, n := range notifiers {
		if n != nil {
			active = append(active, n)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return &MultiNotifier{notifiers: active}
}

func (m *MultiNotifier) Notify(ctx context.Context, inc *domain.Incident, message string) error {
	var errs []error
	for _, n := range m.notifiers {
		if err := n.Notify(ctx, inc, message); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
