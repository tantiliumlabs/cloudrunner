package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"github.com/uptrace/bun"
)

type RoleRepository struct {
	db *bun.DB
}

func NewRoleRepository(db *bun.DB) ports.RoleRepository {
	return &RoleRepository{db: db}
}

func (repository *RoleRepository) Create(ctx context.Context, roleEntity *role.Role) error {
	_, err := repository.db.NewInsert().Model(roleEntity).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *RoleRepository) GetByID(ctx context.Context, id uuid.UUID) (*role.Role, error) {
	roleEntity := new(role.Role)
	err := repository.db.NewSelect().
		Model(roleEntity).
		Relation("Permissions").
		Where("id = ?", id).
		Scan(ctx)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrRoleNotFound
		}
		return nil, err
	}
	return roleEntity, nil
}

func (repository *RoleRepository) GetByName(ctx context.Context, name string) (*role.Role, error) {
	roleEntity := new(role.Role)
	err := repository.db.NewSelect().
		Model(roleEntity).
		Relation("Permissions").
		Where("name = ?", name).
		Scan(ctx)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ports.ErrRoleNotFound
		}
		return nil, err
	}
	return roleEntity, nil
}

func (repository *RoleRepository) Update(ctx context.Context, roleEntity *role.Role) error {
	_, err := repository.db.NewUpdate().Model(roleEntity).WherePK().Exec(ctx)
	return err
}

func (repository *RoleRepository) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*role.Role)(nil)).
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (repository *RoleRepository) List(ctx context.Context) ([]*role.Role, error) {
	var roles []*role.Role
	err := repository.db.NewSelect().
		Model(&roles).
		Relation("Permissions").
		Scan(ctx)
	return roles, err
}

func (repository *RoleRepository) AddPermission(ctx context.Context, roleID uuid.UUID, permission *role.Permission) error {
	permission.RoleID = roleID
	_, err := repository.db.NewInsert().Model(permission).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return ports.ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (repository *RoleRepository) RemovePermission(ctx context.Context, permissionID uuid.UUID) error {
	_, err := repository.db.NewDelete().
		Model((*role.Permission)(nil)).
		Where("id = ?", permissionID).
		Exec(ctx)
	return err
}

func (repository *RoleRepository) ReplacePermissions(ctx context.Context, roleID uuid.UUID, permissions []role.Permission) error {
	return repository.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.NewDelete().
			Model((*role.Permission)(nil)).
			Where("role_id = ?", roleID).
			Exec(ctx)
		if err != nil {
			return err
		}

		if len(permissions) == 0 {
			return nil
		}

		for permissionIndex := range permissions {
			permissions[permissionIndex].RoleID = roleID
			if _, err := tx.NewInsert().Model(&permissions[permissionIndex]).Exec(ctx); err != nil {
				if isUniqueViolation(err) {
					return ports.ErrAlreadyExists
				}
				return err
			}
		}
		return nil
	})
}

func (repository *RoleRepository) ListUsers(ctx context.Context, roleID uuid.UUID, limit, offset int) ([]*user.User, error) {
	var users []*user.User
	err := repository.db.NewSelect().
		Model(&users).
		TableExpr("users AS u").                         // Changed from "auth_service.users AS u"
		Join("JOIN user_roles ur ON ur.user_id = u.id"). // Changed from "auth_service.user_roles"
		Where("ur.role_id = ?", roleID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return users, err
}
