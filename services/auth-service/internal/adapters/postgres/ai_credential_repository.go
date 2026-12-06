package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type AICredentialRepository struct {
	db *bun.DB
}

func NewAICredentialRepository(db *bun.DB) ports.AICredentialRepository {
	return &AICredentialRepository{db: db}
}

func (repository *AICredentialRepository) GetPlatform(ctx context.Context, provider string) (*aicredential.Credential, error) {
	cred := new(aicredential.Credential)
	err := repository.db.NewSelect().
		Model(cred).
		Where("scope = ?", aicredential.ScopePlatform).
		Where("provider = ?", provider).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrAICredentialNotFound
		}
		return nil, err
	}
	return cred, nil
}

func (repository *AICredentialRepository) GetByTenantID(ctx context.Context, tenantID uuid.UUID, provider string) (*aicredential.Credential, error) {
	cred := new(aicredential.Credential)
	err := repository.db.NewSelect().
		Model(cred).
		Where("scope = ?", aicredential.ScopeTenant).
		Where("tenant_id = ?", tenantID).
		Where("provider = ?", provider).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrAICredentialNotFound
		}
		return nil, err
	}
	return cred, nil
}

// Upsert replaces the row for this scope+tenant+provider (there is at
// most one platform row per provider, enforced by the partial unique
// index, and at most one tenant row per tenant+provider, enforced by the
// table's UNIQUE(tenant_id, provider)) -- a tenant rotating their key or
// an admin rotating the host key both go through this same path.
func (repository *AICredentialRepository) Upsert(ctx context.Context, cred *aicredential.Credential) error {
	cred.UpdatedAt = time.Now().UTC()
	conflictCols := "(tenant_id, provider)"
	if cred.Scope == aicredential.ScopePlatform {
		// tenant_id is NULL for a platform row, so the table's own
		// UNIQUE(tenant_id, provider) never fires (NULLs don't collide) --
		// conflict against the partial unique index instead.
		conflictCols = "(provider) WHERE scope = 'platform'"
	}
	_, err := repository.db.NewInsert().
		Model(cred).
		On("CONFLICT " + conflictCols + " DO UPDATE").
		Set("encrypted_key = EXCLUDED.encrypted_key").
		Set("key_last4 = EXCLUDED.key_last4").
		Set("sharing_enabled = EXCLUDED.sharing_enabled").
		Set("quota_requests_per_day = EXCLUDED.quota_requests_per_day").
		Set("quota_tokens_per_month = EXCLUDED.quota_tokens_per_month").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (repository *AICredentialRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*aicredential.Credential)(nil)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (repository *AICredentialRepository) RecordUsage(ctx context.Context, event *aicredential.UsageEvent) error {
	_, err := repository.db.NewInsert().Model(event).Exec(ctx)
	return err
}

func (repository *AICredentialRepository) SumUsageSince(ctx context.Context, tenantID uuid.UUID, provider string, since time.Time) (int, int64, error) {
	var row struct {
		Requests int   `bun:"requests"`
		Tokens   int64 `bun:"tokens"`
	}
	err := repository.db.NewSelect().
		Model((*aicredential.UsageEvent)(nil)).
		ColumnExpr("COUNT(*) AS requests").
		ColumnExpr("COALESCE(SUM(input_tokens + output_tokens), 0) AS tokens").
		Where("tenant_id = ?", tenantID).
		Where("provider = ?", provider).
		Where("created_at >= ?", since).
		Scan(ctx, &row)
	if err != nil {
		return 0, 0, err
	}
	return row.Requests, row.Tokens, nil
}
