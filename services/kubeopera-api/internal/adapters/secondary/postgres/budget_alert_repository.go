package postgres

import (
	"context"
	"database/sql"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// BudgetAlertRepository remembers which budget emails went out.
type BudgetAlertRepository struct {
	db *sql.DB
}

func NewBudgetAlertRepository(db *sql.DB) *BudgetAlertRepository {
	return &BudgetAlertRepository{db: db}
}

func (r *BudgetAlertRepository) Mark(ctx context.Context, k ports.BudgetAlertKey) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO budget_alerts_sent (cloud_space_id, month, kind, pct, cap_cents)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, k.CloudSpaceID, k.Month, k.Kind, k.Pct, k.CapCents)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *BudgetAlertRepository) Unmark(ctx context.Context, k ports.BudgetAlertKey) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM budget_alerts_sent
		WHERE cloud_space_id = $1 AND month = $2 AND kind = $3 AND pct = $4 AND cap_cents = $5`,
		k.CloudSpaceID, k.Month, k.Kind, k.Pct, k.CapCents)
	return err
}
