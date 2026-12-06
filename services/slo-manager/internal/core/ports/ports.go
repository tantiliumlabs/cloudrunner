package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/domain"
)

var ErrNotFound = errors.New("slo not found")

type SLORepository interface {
	Save(ctx context.Context, slo *domain.SLO) error
	Get(ctx context.Context, id string) (*domain.SLO, error)
	List(ctx context.Context, namespace string) ([]domain.SLO, error)
	Update(ctx context.Context, slo *domain.SLO) error
	Delete(ctx context.Context, id string) error

	RecordEvaluations(ctx context.Context, evals []domain.Evaluation) error
	Evaluations(ctx context.Context, sloID string, from time.Time) ([]domain.Evaluation, error)
	// MarkAlert records an alert and reports whether it's new.
	MarkAlert(ctx context.Context, sloID, severity string, periodStart time.Time) (bool, error)
}

type MetricsClient interface {
	// QueryInstant returns the first series' value, and false when the
	// result was empty (no data).
	QueryInstant(ctx context.Context, query string) (float64, bool, error)
}

// Notifier tells on-call about a burning SLO.
type Notifier interface {
	Notify(ctx context.Context, subject, body string) error
}
