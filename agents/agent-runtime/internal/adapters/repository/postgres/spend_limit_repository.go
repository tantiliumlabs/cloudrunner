package postgres

import (
	"context"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// SpendLimitRepository stores spend caps in agents.spend_limits.
type SpendLimitRepository struct {
	db *bun.DB
}

func NewSpendLimitRepository(db *bun.DB) *SpendLimitRepository { return &SpendLimitRepository{db: db} }

func (r *SpendLimitRepository) ListSpendLimits(ctx context.Context) ([]domain.SpendLimit, error) {
	var out []domain.SpendLimit
	err := r.db.NewSelect().Model(&out).Order("scope").Scan(ctx)
	return out, err
}

func (r *SpendLimitRepository) PutSpendLimit(ctx context.Context, l *domain.SpendLimit) error {
	_, err := r.db.NewInsert().Model(l).
		On("CONFLICT (scope) DO UPDATE").
		Set("monthly_usd = EXCLUDED.monthly_usd").
		Set("updated_by = EXCLUDED.updated_by").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *SpendLimitRepository) DeleteSpendLimit(ctx context.Context, scope string) error {
	_, err := r.db.NewDelete().Model((*domain.SpendLimit)(nil)).Where("scope = ?", scope).Exec(ctx)
	return err
}
