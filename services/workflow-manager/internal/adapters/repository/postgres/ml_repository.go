package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// ---- model registry ---------------------------------------------------------------

func (r *Repository) RegisterVersion(ctx context.Context, m *domain.MLModel, v *domain.MLModelVersion, uriFor func(int) string) (bool, error) {
	created := false
	framework, task := m.Framework, m.Task
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// Create the model on first use; then lock its row, so concurrent
		// registrations of the same model get consecutive versions.
		if _, err := tx.NewInsert().Model(m).ExcludeColumn("id", "created_at", "updated_at", "latest_version", "production_version").
			On("CONFLICT (tenant_id, name) DO NOTHING").Exec(ctx); err != nil {
			return err
		}
		if err := tx.NewSelect().Model(m).Where("tenant_id = ?", m.TenantID).Where("name = ?", m.Name).For("UPDATE").Scan(ctx); err != nil {
			return err
		}
		existing := new(domain.MLModelVersion)
		err := tx.NewSelect().Model(existing).Where("model_id = ?", m.ID).Where("run_uid = ?", v.RunUID).Scan(ctx)
		switch {
		case err == nil:
			*v = *existing
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		m.LatestVersion++
		m.Framework, m.Task = framework, task
		v.ModelID, v.TenantID, v.Version = m.ID, m.TenantID, m.LatestVersion
		v.URI = uriFor(v.Version)
		if v.Status == "" {
			v.Status = domain.ModelRegistered
		}
		if v.Scorecard == nil {
			v.Scorecard = map[string]float64{}
		}
		if _, err := tx.NewInsert().Model(v).Returning("id, created_at, updated_at").Exec(ctx); err != nil {
			return err
		}
		m.UpdatedAt = time.Now()
		if _, err := tx.NewUpdate().Model(m).Column("latest_version", "framework", "task", "updated_at").WherePK().Exec(ctx); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

func (r *Repository) GetModel(ctx context.Context, tenantID, id string) (*domain.MLModel, error) {
	m := new(domain.MLModel)
	q := r.db.NewSelect().Model(m).Where("id = ?", id)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
		return nil, nil
	}
	return m, err
}

func (r *Repository) FindModel(ctx context.Context, tenantID, name string) (*domain.MLModel, error) {
	m := new(domain.MLModel)
	err := r.db.NewSelect().Model(m).Where("tenant_id = ?", tenantID).Where("name = ?", name).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *Repository) ListModels(ctx context.Context, tenantID string) ([]domain.MLModel, error) {
	out := []domain.MLModel{}
	q := r.db.NewSelect().Model(&out).OrderExpr("name")
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.Scan(ctx)
	return out, err
}

func (r *Repository) SetProductionVersion(ctx context.Context, modelID string, version *int) error {
	_, err := r.db.NewUpdate().Model((*domain.MLModel)(nil)).
		Set("production_version = ?", version).Set("updated_at = ?", time.Now()).
		Where("id = ?", modelID).Exec(ctx)
	return err
}

func (r *Repository) GetModelVersion(ctx context.Context, modelID string, version int) (*domain.MLModelVersion, error) {
	v := new(domain.MLModelVersion)
	err := r.db.NewSelect().Model(v).Where("model_id = ?", modelID).Where("version = ?", version).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
		return nil, nil
	}
	return v, err
}

func (r *Repository) ListModelVersions(ctx context.Context, modelID string) ([]domain.MLModelVersion, error) {
	out := []domain.MLModelVersion{}
	err := r.db.NewSelect().Model(&out).Where("model_id = ?", modelID).OrderExpr("version DESC").Scan(ctx)
	return out, err
}

// UpdateModelVersion saves a version's state; its files, URI, lineage and
// number never change.
func (r *Repository) UpdateModelVersion(ctx context.Context, v *domain.MLModelVersion) error {
	v.UpdatedAt = time.Now()
	_, err := r.db.NewUpdate().Model(v).Column("status", "scorecard", "gate_result", "updated_at").WherePK().Exec(ctx)
	return err
}

// ---- deployments ---------------------------------------------------------------

func (r *Repository) GetDeployment(ctx context.Context, modelID, env string) (*domain.MLDeployment, error) {
	d := new(domain.MLDeployment)
	err := r.db.NewSelect().Model(d).Where("model_id = ?", modelID).Where("env = ?", env).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
		return nil, nil
	}
	return d, err
}

func (r *Repository) ListDeployments(ctx context.Context, modelID string) ([]domain.MLDeployment, error) {
	out := []domain.MLDeployment{}
	err := r.db.NewSelect().Model(&out).Where("model_id = ?", modelID).OrderExpr("env").Scan(ctx)
	return out, err
}

func (r *Repository) SaveDeployment(ctx context.Context, d *domain.MLDeployment) error {
	d.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(d).ExcludeColumn("id", "created_at").
		On("CONFLICT (model_id, env) DO UPDATE").
		Set("namespace = EXCLUDED.namespace").Set("service = EXCLUDED.service").
		Set("version = EXCLUDED.version").Set("canary_version = EXCLUDED.canary_version").
		Set("canary_percent = EXCLUDED.canary_percent").Set("status = EXCLUDED.status").
		Set("message = EXCLUDED.message").Set("host = EXCLUDED.host").Set("token_hash = EXCLUDED.token_hash").
		Set("run_uid = EXCLUDED.run_uid").Set("updated_at = EXCLUDED.updated_at").
		Returning("id, created_at").Exec(ctx)
	return err
}

func (r *Repository) DeploymentByHost(ctx context.Context, host string) (*domain.MLDeployment, error) {
	d := new(domain.MLDeployment)
	err := r.db.NewSelect().Model(d).Where("host = ?", host).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// ---- ML stage controller ---------------------------------------------------------

func (r *Repository) GetStageAction(ctx context.Context, runUID, stage string) (*domain.MLStageAction, error) {
	a := new(domain.MLStageAction)
	err := r.db.NewSelect().Model(a).Where("run_uid = ?", runUID).Where("stage = ?", stage).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

func (r *Repository) SaveStageAction(ctx context.Context, a *domain.MLStageAction) error {
	a.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(a).ExcludeColumn("created_at").
		On("CONFLICT (run_uid, stage) DO UPDATE").
		Set("result = EXCLUDED.result").Set("detail = EXCLUDED.detail").Set("outputs = EXCLUDED.outputs").
		Set("state = EXCLUDED.state").Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *Repository) ListStageActions(ctx context.Context, stage, result string) ([]domain.MLStageAction, error) {
	out := []domain.MLStageAction{}
	err := r.db.NewSelect().Model(&out).Where("stage = ?", stage).Where("result = ?", result).
		OrderExpr("created_at DESC").Limit(500).Scan(ctx)
	return out, err
}
