package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type AppRepository struct {
	db *bun.DB
}

func NewAppRepository(db *bun.DB) ports.AppRepository {
	return &AppRepository{db: db}
}

func (repository *AppRepository) Create(ctx context.Context, appEntity *app.App) error {
	_, err := repository.db.NewInsert().Model(appEntity).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *AppRepository) GetByID(ctx context.Context, id uuid.UUID) (*app.App, error) {
	appEntity := new(app.App)
	err := repository.db.NewSelect().Model(appEntity).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrAppNotFound
		}
		return nil, err
	}
	return appEntity, nil
}

func (repository *AppRepository) List(ctx context.Context, limit, offset int) ([]*app.App, error) {
	var apps []*app.App
	err := repository.db.NewSelect().Model(&apps).Limit(limit).Offset(offset).Scan(ctx)
	return apps, err
}

func (repository *AppRepository) ListByCloudSpace(ctx context.Context, spaceID uuid.UUID, limit, offset int) ([]*app.App, error) {
	var apps []*app.App
	err := repository.db.NewSelect().Model(&apps).Where("space_id = ?", spaceID).Limit(limit).Offset(offset).Scan(ctx)
	return apps, err
}

func (repository *AppRepository) Update(ctx context.Context, appEntity *app.App) error {
	_, err := repository.db.NewUpdate().Model(appEntity).WherePK().Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *AppRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().Model((*app.App)(nil)).Where("id = ?", id).Exec(ctx)
	return err
}

func (repository *AppRepository) AssignUser(ctx context.Context, appID, userID uuid.UUID) error {
	appUser := &app.AppUser{AppID: appID, UserID: userID}
	_, err := repository.db.NewInsert().Model(appUser).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *AppRepository) RemoveUser(ctx context.Context, appID, userID uuid.UUID) error {
	_, err := repository.db.NewDelete().Model((*app.AppUser)(nil)).Where("app_id = ? AND user_id = ?", appID, userID).Exec(ctx)
	return err
}

func (repository *AppRepository) IsUserAssigned(ctx context.Context, appID, userID uuid.UUID) (bool, error) {
	count, err := repository.db.NewSelect().
		Model((*app.AppUser)(nil)).
		Where("app_id = ? AND user_id = ?", appID, userID).
		Count(ctx)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (repository *AppRepository) ListUsers(ctx context.Context, appID uuid.UUID, limit, offset int) ([]*user.User, error) {
	var users []*user.User
	err := repository.db.NewSelect().
		Model(&users).
		TableExpr("users AS u").                        // Changed from "auth_service.users AS u"
		Join("JOIN app_users au ON au.user_id = u.id"). // Changed from "auth_service.app_users"
		Where("au.app_id = ?", appID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return users, err
}

func (repository *AppRepository) ListAppsForUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*app.App, error) {
	var apps []*app.App
	err := repository.db.NewSelect().
		Model(&apps).
		TableExpr("apps AS a").                        // Changed from "auth_service.apps AS a"
		Join("JOIN app_users au ON au.app_id = a.id"). // Changed from "auth_service.app_users"
		Where("au.user_id = ?", userID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return apps, err
}
