package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type UserRepository struct {
	db *bun.DB
}

func NewUserRepository(db *bun.DB) ports.UserRepository {
	return &UserRepository{db: db}
}

func (repository *UserRepository) Create(ctx context.Context, userEntity *user.User) (*user.User, error) {
	_, err := repository.db.NewInsert().
		Model(userEntity).
		Returning("id").
		Exec(ctx)

	if err != nil {
		if isUniqueViolation(err) {
			return nil, ports.ErrAlreadyExists
		}
		return nil, err
	}

	return userEntity, nil
}

func (repository *UserRepository) GetByID(ctx context.Context, id uuid.UUID) (*user.User, error) {
	userEntity := new(user.User)
	err := repository.db.NewSelect().
		Model(userEntity).
		Relation("Roles.Permissions").
		Where("id = ?", id).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrUserNotFound
		}
		return nil, err
	}
	return userEntity, nil
}

func (repository *UserRepository) GetByEmail(ctx context.Context, email string) (*user.User, error) {
	userEntity := new(user.User)
	err := repository.db.NewSelect().
		Model(userEntity).
		Relation("Roles.Permissions").
		Where("email = ?", email).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrUserNotFound
		}
		return nil, err
	}
	return userEntity, nil
}

func (repository *UserRepository) GetByUsername(ctx context.Context, username string) (*user.User, error) {
	userEntity := new(user.User)
	err := repository.db.NewSelect().
		Model(userEntity).
		Relation("Roles.Permissions").
		Where("username = ?", username).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrUserNotFound
		}
		return nil, err
	}
	return userEntity, nil
}

func (repository *UserRepository) Update(ctx context.Context, userEntity *user.User) error {
	_, err := repository.db.NewUpdate().
		Model(userEntity).
		WherePK().
		Exec(ctx)
	return err
}

// Delete removes the user for good. A soft delete kept the row, and with it
// the email and username, which are unique across every row, so the address
// could never register again. The foreign keys cascade, so the user's roles,
// sessions (refresh tokens), API keys, OAuth links, OTPs and app memberships
// go with it. Deleting a user that does not exist returns ErrUserNotFound.
func (repository *UserRepository) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := repository.db.NewDelete().
		Model((*user.User)(nil)).
		Where("id = ?", id).
		ForceDelete().
		Exec(ctx)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ports.ErrUserNotFound
	}
	return nil
}

func (repository *UserRepository) List(ctx context.Context, limit, offset int) ([]*user.User, error) {
	var users []*user.User
	err := repository.db.NewSelect().
		Model(&users).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return users, err
}

func (repository *UserRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*user.User, error) {
	var users []*user.User
	err := repository.db.NewSelect().
		Model(&users).
		Relation("Roles").
		Where("tenant_id = ?", tenantID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return users, err
}

func (repository *UserRepository) CountByTenant(ctx context.Context, tenantID uuid.UUID) (int, error) {
	return repository.db.NewSelect().
		Model((*user.User)(nil)).
		Where("tenant_id = ?", tenantID).
		Count(ctx)
}

func (repository *UserRepository) AssignRole(ctx context.Context, userID, roleID uuid.UUID) error {
	type UserRole struct {
		UserID uuid.UUID `bun:"user_id,pk"`
		RoleID uuid.UUID `bun:"role_id,pk"`
	}

	userRole := &UserRole{UserID: userID, RoleID: roleID}
	_, err := repository.db.NewInsert().Model(userRole).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *UserRepository) RemoveRole(ctx context.Context, userID, roleID uuid.UUID) error {
	type UserRole struct {
		UserID uuid.UUID `bun:"user_id,pk"`
		RoleID uuid.UUID `bun:"role_id,pk"`
	}

	_, err := repository.db.NewDelete().
		Model((*UserRole)(nil)).
		Where("user_id = ? AND role_id = ?", userID, roleID).
		Exec(ctx)
	return err
}
