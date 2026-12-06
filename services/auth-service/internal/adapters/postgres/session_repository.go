package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/session"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type SessionRepository struct {
	db *bun.DB
}

func NewSessionRepository(db *bun.DB) ports.SessionRepository {
	return &SessionRepository{db: db}
}

func (repository *SessionRepository) Create(ctx context.Context, sessionEntity *session.Session) error {
	_, err := repository.db.NewInsert().Model(sessionEntity).Exec(ctx)
	return err
}

func (repository *SessionRepository) GetByToken(ctx context.Context, token string) (*session.Session, error) {
	sessionEntity := new(session.Session)
	err := repository.db.NewSelect().
		Model(sessionEntity).
		Where("token = ?", token).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrSessionNotFound
		}
		return nil, err
	}

	// Check if session is expired or revoked
	if sessionEntity.IsExpired() {
		return nil, ports.ErrTokenExpired
	}
	if sessionEntity.IsRevoked() {
		return nil, ports.ErrTokenRevoked
	}

	return sessionEntity, nil
}

func (repository *SessionRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*session.Session, error) {
	var sessions []*session.Session
	err := repository.db.NewSelect().
		Model(&sessions).
		Where("user_id = ?", userID).
		Where("revoked_at IS NULL").
		Where("expires_at > ?", time.Now()).
		Scan(ctx)
	return sessions, err
}

func (repository *SessionRepository) Update(ctx context.Context, sessionEntity *session.Session) error {
	_, err := repository.db.NewUpdate().Model(sessionEntity).WherePK().Exec(ctx)
	return err
}

func (repository *SessionRepository) Revoke(ctx context.Context, token string) error {
	now := time.Now()
	_, err := repository.db.NewUpdate().
		Model((*session.Session)(nil)).
		Set("revoked_at = ?", now).
		Where("token = ?", token).
		Exec(ctx)
	return err
}

func (repository *SessionRepository) RevokeAllForUser(ctx context.Context, userID uuid.UUID) error {
	now := time.Now()
	_, err := repository.db.NewUpdate().
		Model((*session.Session)(nil)).
		Set("revoked_at = ?", now).
		Where("user_id = ?", userID).
		Where("revoked_at IS NULL").
		Exec(ctx)
	return err
}

func (repository *SessionRepository) DeleteExpired(ctx context.Context) error {
	_, err := repository.db.NewDelete().
		Model((*session.Session)(nil)).
		Where("expires_at < ?", time.Now()).
		Exec(ctx)
	return err
}
