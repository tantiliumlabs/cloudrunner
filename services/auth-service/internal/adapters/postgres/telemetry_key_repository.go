package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type TelemetryKeyRepository struct {
	db *bun.DB
}

func NewTelemetryKeyRepository(db *bun.DB) ports.TelemetryKeyRepository {
	return &TelemetryKeyRepository{db: db}
}

func (r *TelemetryKeyRepository) Create(ctx context.Context, key *telemetrykey.Key) error {
	_, err := r.db.NewInsert().Model(key).Returning("*").Exec(ctx)
	return err
}

func (r *TelemetryKeyRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*telemetrykey.Key, error) {
	var keys []*telemetrykey.Key
	err := r.db.NewSelect().Model(&keys).
		Where("tenant_id = ?", tenantID).
		Where("revoked_at IS NULL").
		Order("created_at DESC").
		Scan(ctx)
	return keys, err
}

func (r *TelemetryKeyRepository) GetActiveByHash(ctx context.Context, keyHash string) (*telemetrykey.Key, error) {
	key := new(telemetrykey.Key)
	err := r.db.NewSelect().Model(key).
		Where("key_hash = ?", keyHash).
		Where("revoked_at IS NULL").
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrTelemetryKeyNotFound
	}
	return key, err
}

func (r *TelemetryKeyRepository) Revoke(ctx context.Context, tenantID, id uuid.UUID) error {
	res, err := r.db.NewUpdate().Model((*telemetrykey.Key)(nil)).
		Set("revoked_at = ?", time.Now()).
		Where("id = ?", id).
		Where("tenant_id = ?", tenantID).
		Where("revoked_at IS NULL").
		Exec(ctx)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ports.ErrTelemetryKeyNotFound
	}
	return nil
}

func (r *TelemetryKeyRepository) TouchLastUsed(ctx context.Context, id uuid.UUID, at time.Time) error {
	_, err := r.db.NewUpdate().Model((*telemetrykey.Key)(nil)).
		Set("last_used_at = ?", at).
		Where("id = ?", id).
		Exec(ctx)
	return err
}
