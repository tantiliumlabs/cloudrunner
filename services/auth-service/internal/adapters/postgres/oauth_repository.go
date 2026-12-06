package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/oauth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type OAuthRepository struct {
	db *bun.DB
}

func NewOAuthRepository(db *bun.DB) ports.OAuthRepository {
	return &OAuthRepository{db: db}
}

func (repository *OAuthRepository) Create(ctx context.Context, conn *oauth.OAuthConnection) error {
	_, err := repository.db.NewInsert().Model(conn).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *OAuthRepository) GetByProviderID(ctx context.Context, provider oauth.OAuthProvider, providerID string) (*oauth.OAuthConnection, error) {
	connection := new(oauth.OAuthConnection)
	err := repository.db.NewSelect().
		Model(connection).
		Where("provider = ? AND provider_id = ?", provider, providerID).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrNotFound
		}
		return nil, err
	}
	return connection, nil
}

func (repository *OAuthRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*oauth.OAuthConnection, error) {
	var conns []*oauth.OAuthConnection
	err := repository.db.NewSelect().
		Model(&conns).
		Where("user_id = ?", userID).
		Scan(ctx)
	return conns, err
}

func (repository *OAuthRepository) Update(ctx context.Context, conn *oauth.OAuthConnection) error {
	_, err := repository.db.NewUpdate().Model(conn).WherePK().Exec(ctx)
	return err
}

func (repository *OAuthRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*oauth.OAuthConnection)(nil)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}
