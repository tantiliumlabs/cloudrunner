package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/otp"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type OTPRepository struct {
	db *bun.DB
}

func NewOTPRepository(db *bun.DB) ports.OTPRepository {
	return &OTPRepository{db: db}
}

func (repository *OTPRepository) Create(ctx context.Context, otpEntity *otp.OTP) error {
	_, err := repository.db.NewInsert().Model(otpEntity).Exec(ctx)
	return err
}

func (repository *OTPRepository) GetByCode(ctx context.Context, userID uuid.UUID, code string) (*otp.OTP, error) {
	otpEntity := new(otp.OTP)
	err := repository.db.NewSelect().
		Model(otpEntity).
		Where("user_id = ? AND code = ?", userID, code).
		Where("expires_at > ?", time.Now()).
		Where("used_at IS NULL").
		Order("created_at DESC").
		Limit(1).
		Scan(ctx)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrOTPNotFound
		}
		return nil, err
	}

	return otpEntity, nil
}

func (repository *OTPRepository) MarkAsUsed(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	_, err := repository.db.NewUpdate().
		Model((*otp.OTP)(nil)).
		Set("used_at = ?", now).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (repository *OTPRepository) DeleteExpired(ctx context.Context) error {
	_, err := repository.db.NewDelete().
		Model((*otp.OTP)(nil)).
		Where("expires_at < ?", time.Now()).
		Exec(ctx)
	return err
}
