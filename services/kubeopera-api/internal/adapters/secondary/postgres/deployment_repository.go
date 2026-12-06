package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type DeploymentRepository struct {
	db *sql.DB
}

func NewDeploymentRepository(db *sql.DB) *DeploymentRepository {
	return &DeploymentRepository{db: db}
}

func (r *DeploymentRepository) Create(ctx context.Context, deployment *models.Deployment) error {
	query := `
		INSERT INTO deployments (
			id, app_id, revision, version, status, strategy,
			deployed_at, deployed_by, image, environment, notes, is_current
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`

	_, err := r.db.ExecContext(ctx, query,
		deployment.ID,
		deployment.AppID,
		deployment.Revision,
		deployment.Version,
		deployment.Status,
		deployment.Strategy,
		deployment.DeployedAt,
		deployment.DeployedBy,
		deployment.Image,
		deployment.Environment,
		deployment.Notes,
		deployment.IsCurrent,
	)
	return err
}

func (r *DeploymentRepository) FindByID(ctx context.Context, id, tenantID string) (*models.Deployment, error) {
	query := `
		SELECT d.id, d.app_id, d.revision, d.version, d.status, d.strategy,
		       d.deployed_at, d.deployed_by, d.image, d.environment, d.notes, d.is_current
		FROM deployments d
		JOIN apps a ON a.id = d.app_id
		WHERE d.id = $1 AND ($2 = '' OR a.tenant_id = $2)
	`

	d := &models.Deployment{}
	err := r.db.QueryRowContext(ctx, query, id, tenantID).Scan(
		&d.ID,
		&d.AppID,
		&d.Revision,
		&d.Version,
		&d.Status,
		&d.Strategy,
		&d.DeployedAt,
		&d.DeployedBy,
		&d.Image,
		&d.Environment,
		&d.Notes,
		&d.IsCurrent,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("deployment not found")
	}
	return d, err
}

func (r *DeploymentRepository) FindByAppID(ctx context.Context, appID string, filter ports.DeploymentFilter) ([]*models.Deployment, int, error) {
	query := `
		SELECT d.id, d.app_id, d.revision, d.version, d.status, d.strategy,
		       d.deployed_at, d.deployed_by, d.image, d.environment, d.notes, d.is_current
		FROM deployments d
		JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND ($4 = '' OR a.tenant_id = $4)
		ORDER BY d.deployed_at DESC
		LIMIT $2 OFFSET $3
	`

	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	rows, err := r.db.QueryContext(ctx, query, appID, limit, offset, filter.TenantID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var deployments []*models.Deployment
	for rows.Next() {
		d := &models.Deployment{}
		if err := rows.Scan(
			&d.ID,
			&d.AppID,
			&d.Revision,
			&d.Version,
			&d.Status,
			&d.Strategy,
			&d.DeployedAt,
			&d.DeployedBy,
			&d.Image,
			&d.Environment,
			&d.Notes,
			&d.IsCurrent,
		); err != nil {
			return nil, 0, err
		}
		deployments = append(deployments, d)
	}

	// Total count for pagination
	countQuery := `
		SELECT COUNT(*)
		FROM deployments d
		JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND ($2 = '' OR a.tenant_id = $2)
	`
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, appID, filter.TenantID).Scan(&total); err != nil {
		return nil, 0, err
	}

	return deployments, total, nil
}

func (r *DeploymentRepository) Update(ctx context.Context, deployment *models.Deployment) error {
	query := `
		UPDATE deployments
		SET revision = $1,
		    version = $2,
		    status = $3,
		    strategy = $4,
		    deployed_at = $5,
		    deployed_by = $6,
		    image = $7,
		    environment = $8,
		    notes = $9,
		    is_current = $10
		WHERE id = $11
	`

	_, err := r.db.ExecContext(ctx, query,
		deployment.Revision,
		deployment.Version,
		deployment.Status,
		deployment.Strategy,
		deployment.DeployedAt,
		deployment.DeployedBy,
		deployment.Image,
		deployment.Environment,
		deployment.Notes,
		deployment.IsCurrent,
		deployment.ID,
	)
	return err
}

func (r *DeploymentRepository) UpdateTags(ctx context.Context, id string, tags []string) error {
	// Tags may not be persisted yet; this is a placeholder for future schema extension.
	// For now, we ignore tags to keep compatibility with the current schema.
	return nil
}

func (r *DeploymentRepository) UpdateNotes(ctx context.Context, id, notes, tenantID string) error {
	query := `
		UPDATE deployments d
		SET notes = $1
		FROM apps a
		WHERE d.id = $2 AND a.id = d.app_id AND ($3 = '' OR a.tenant_id = $3)
	`
	result, err := r.db.ExecContext(ctx, query, notes, id, tenantID)
	if err != nil {
		return err
	}
	return checkRowsAffected(result)
}

func (r *DeploymentRepository) FindCurrentByAppID(ctx context.Context, appID, tenantID string) (*models.Deployment, error) {
	query := `
		SELECT d.id, d.app_id, d.revision, d.version, d.status, d.strategy,
		       d.deployed_at, d.deployed_by, d.image, d.environment, d.notes, d.is_current
		FROM deployments d
		JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND d.is_current = TRUE AND ($2 = '' OR a.tenant_id = $2)
		ORDER BY d.deployed_at DESC
		LIMIT 1
	`

	d := &models.Deployment{}
	err := r.db.QueryRowContext(ctx, query, appID, tenantID).Scan(
		&d.ID,
		&d.AppID,
		&d.Revision,
		&d.Version,
		&d.Status,
		&d.Strategy,
		&d.DeployedAt,
		&d.DeployedBy,
		&d.Image,
		&d.Environment,
		&d.Notes,
		&d.IsCurrent,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("deployment not found")
	}
	return d, err
}
