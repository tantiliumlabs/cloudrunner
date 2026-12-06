package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type AppRepository struct {
	db *sql.DB
}

func NewAppRepository(db *sql.DB) *AppRepository {
	return &AppRepository{db: db}
}

func (r *AppRepository) Create(ctx context.Context, app *models.App) error {
	source, err := json.Marshal(app.Source)
	if err != nil {
		return fmt.Errorf("marshal source: %w", err)
	}
	config, err := json.Marshal(app.Configuration)
	if err != nil {
		return fmt.Errorf("marshal configuration: %w", err)
	}
	workload, err := marshalWorkload(app.Workload)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO apps (id, name, status, health, cluster, namespace, version, tenant_id, cloud_space_id, image, source, configuration, created_at, updated_at, tenant_cr_name, kind, workload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	`
	_, err = r.db.ExecContext(ctx, query,
		app.ID, app.Name, app.Status, app.Health,
		app.Cluster, app.Namespace, app.Version,
		app.TenantID, app.CloudSpaceID,
		app.Image, source, config,
		app.CreatedAt, app.UpdatedAt, app.TenantCRName,
		string(app.EffectiveKind()), workload,
	)
	return err
}

func (r *AppRepository) FindByID(ctx context.Context, id, tenantID string) (*models.App, error) {
	query := `
		SELECT id, name, status, health, cluster, namespace, version, tenant_id, cloud_space_id,
		       domain_type, business_description, image, source, configuration, created_at, updated_at, tenant_cr_name,
		       kind, workload
		FROM apps
		WHERE id = $1 AND ($2 = '' OR tenant_id = $2)
	`

	app := &models.App{}
	var source, config, workload []byte
	err := r.db.QueryRowContext(ctx, query, id, tenantID).Scan(
		&app.ID, &app.Name, &app.Status, &app.Health,
		&app.Cluster, &app.Namespace, &app.Version,
		&app.TenantID, &app.CloudSpaceID,
		&app.DomainType, &app.BusinessDescription,
		&app.Image, &source, &config,
		&app.CreatedAt, &app.UpdatedAt, &app.TenantCRName,
		&app.Kind, &workload,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("app not found")
	}
	if err != nil {
		return nil, err
	}
	if err := unmarshalAppJSON(source, &app.Source); err != nil {
		return nil, fmt.Errorf("unmarshal source: %w", err)
	}
	if err := unmarshalAppJSON(config, &app.Configuration); err != nil {
		return nil, fmt.Errorf("unmarshal configuration: %w", err)
	}
	if err := unmarshalWorkload(app, workload); err != nil {
		return nil, err
	}
	return app, nil
}

// marshalWorkload stores a web app's absent workload as the column's own
// '{}' default.
func marshalWorkload(w *models.Workload) ([]byte, error) {
	if w == nil {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, fmt.Errorf("marshal workload: %w", err)
	}
	return b, nil
}

// unmarshalWorkload leaves Workload nil for web apps, whose column holds
// the '{}' default.
func unmarshalWorkload(app *models.App, raw []byte) error {
	if app.EffectiveKind() == models.AppKindWeb || len(raw) == 0 {
		return nil
	}
	app.Workload = &models.Workload{}
	if err := json.Unmarshal(raw, app.Workload); err != nil {
		return fmt.Errorf("unmarshal workload: %w", err)
	}
	return nil
}

// unmarshalAppJSON no-ops on an empty/null JSONB value instead of erroring
// -- rows written before this column existed (or by anything that doesn't
// set it) read back as NULL, not "{}".
func unmarshalAppJSON(raw []byte, dest interface{}) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

func (r *AppRepository) FindAll(ctx context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	query := `
		SELECT id, name, status, health, cluster, namespace, version, tenant_id, cloud_space_id,
		       image, source, configuration, created_at, updated_at, tenant_cr_name,
		       kind, workload
		FROM apps
		WHERE ($1 = '' OR status = $1)
		  AND ($2 = '' OR cluster = $2)
		  AND ($3 = '' OR name ILIKE '%' || $3 || '%')
		  AND ($4 = '' OR tenant_id = $4)
		  AND ($5 = '' OR cloud_space_id = $5)
		  AND ($6 = '' OR namespace = $6)
		  AND ($7 = '' OR tenant_cr_name = $7)
		  AND ($10 = '' OR kind = $10)
		  AND ($11 = '' OR workload->>'source_app_id' = $11)
		  AND (NOT $12::boolean OR COALESCE(workload->>'source_app_id', '') <> '')
		  AND ($13 = '' OR workload->'queue'->>'managed_queue_id' = $13)
		ORDER BY created_at DESC
		LIMIT $8 OFFSET $9
	`

	page := filter.Page
	if page < 1 {
		page = 1
	}
	perPage := filter.PerPage
	if perPage < 1 {
		perPage = 20
	}
	limit := perPage
	offset := (page - 1) * perPage

	rows, err := r.db.QueryContext(ctx, query,
		filter.Status,
		filter.Cluster,
		filter.Search,
		filter.TenantID,
		filter.CloudSpaceID,
		filter.Namespace,
		filter.TenantCRName,
		limit,
		offset,
		filter.Kind,
		filter.SourceAppID,
		filter.HasImageSource,
		filter.ManagedQueueID,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var apps []*models.App
	for rows.Next() {
		app := &models.App{}
		var source, config, workload []byte
		if err := rows.Scan(
			&app.ID, &app.Name, &app.Status, &app.Health, &app.Cluster, &app.Namespace, &app.Version,
			&app.TenantID, &app.CloudSpaceID, &app.Image, &source, &config,
			&app.CreatedAt, &app.UpdatedAt, &app.TenantCRName,
			&app.Kind, &workload,
		); err != nil {
			return nil, 0, err
		}
		if err := unmarshalAppJSON(source, &app.Source); err != nil {
			return nil, 0, fmt.Errorf("unmarshal source: %w", err)
		}
		if err := unmarshalAppJSON(config, &app.Configuration); err != nil {
			return nil, 0, fmt.Errorf("unmarshal configuration: %w", err)
		}
		if err := unmarshalWorkload(app, workload); err != nil {
			return nil, 0, err
		}
		apps = append(apps, app)
	}

	countQuery := `
		SELECT COUNT(*)
		FROM apps
		WHERE ($1 = '' OR status = $1)
		  AND ($2 = '' OR cluster = $2)
		  AND ($3 = '' OR name ILIKE '%' || $3 || '%')
		  AND ($4 = '' OR tenant_id = $4)
		  AND ($5 = '' OR cloud_space_id = $5)
		  AND ($6 = '' OR namespace = $6)
		  AND ($7 = '' OR tenant_cr_name = $7)
		  AND ($8 = '' OR kind = $8)
		  AND ($9 = '' OR workload->>'source_app_id' = $9)
		  AND (NOT $10::boolean OR COALESCE(workload->>'source_app_id', '') <> '')
		  AND ($11 = '' OR workload->'queue'->>'managed_queue_id' = $11)
	`
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery,
		filter.Status,
		filter.Cluster,
		filter.Search,
		filter.TenantID,
		filter.CloudSpaceID,
		filter.Namespace,
		filter.TenantCRName,
		filter.Kind,
		filter.SourceAppID,
		filter.HasImageSource,
		filter.ManagedQueueID,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	return apps, total, nil
}

func (r *AppRepository) Update(ctx context.Context, app *models.App, tenantID string) error {
	source, err := json.Marshal(app.Source)
	if err != nil {
		return fmt.Errorf("marshal source: %w", err)
	}
	config, err := json.Marshal(app.Configuration)
	if err != nil {
		return fmt.Errorf("marshal configuration: %w", err)
	}
	workload, err := marshalWorkload(app.Workload)
	if err != nil {
		return err
	}

	// kind is deliberately never updated: it is fixed at creation.
	query := `
		UPDATE apps
		SET name=$1, status=$2, health=$3, image=$4, source=$5, configuration=$6, updated_at=$7, tenant_cr_name=$8, workload=$11
		WHERE id=$9 AND ($10 = '' OR tenant_id = $10)
	`
	result, err := r.db.ExecContext(ctx, query,
		app.Name, app.Status, app.Health,
		app.Image, source, config,
		app.UpdatedAt, app.TenantCRName, app.ID, tenantID,
		workload,
	)
	if err != nil {
		return err
	}
	return checkRowsAffected(result)
}

func (r *AppRepository) UpdateDomain(ctx context.Context, id, tenantID, domainType, businessDescription string) error {
	query := `UPDATE apps SET domain_type=$1, business_description=$2, updated_at=$3 WHERE id=$4 AND ($5 = '' OR tenant_id = $5)`
	result, err := r.db.ExecContext(ctx, query, domainType, businessDescription, time.Now(), id, tenantID)
	if err != nil {
		return err
	}
	return checkRowsAffected(result)
}

func (r *AppRepository) Delete(ctx context.Context, id, tenantID string) error {
	query := `DELETE FROM apps WHERE id = $1 AND ($2 = '' OR tenant_id = $2)`
	result, err := r.db.ExecContext(ctx, query, id, tenantID)
	if err != nil {
		return err
	}
	return checkRowsAffected(result)
}
