package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

type Repository struct {
	db *bun.DB
}

func NewRepository(db *bun.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) Create(ctx context.Context, b *domain.Build) error {
	_, err := r.db.NewInsert().Model(b).Exec(ctx)
	if err != nil {
		return fmt.Errorf("insert build: %w", err)
	}
	return nil
}

// Get: same empty-tenantID-means-admin convention as the build-configs
// repository -- see ListBuildConfigs's comment.
func (r *Repository) Get(ctx context.Context, tenantID, id string) (*domain.Build, error) {
	b := new(domain.Build)
	err := r.db.NewSelect().Model(b).Where("id = ? AND (? = '' OR tenant_id = ?)", id, tenantID, tenantID).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("build not found")
		}
		return nil, fmt.Errorf("get build: %w", err)
	}
	return b, nil
}

func (r *Repository) GetUnscoped(ctx context.Context, id string) (*domain.Build, error) {
	b := new(domain.Build)
	err := r.db.NewSelect().Model(b).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("build not found")
		}
		return nil, fmt.Errorf("get build: %w", err)
	}
	return b, nil
}

// List: same empty-tenantID-means-admin convention as the build-configs
// repository.
func (r *Repository) List(ctx context.Context, tenantID, appID string, limit int) ([]*domain.Build, error) {
	var builds []*domain.Build
	q := r.db.NewSelect().Model(&builds).OrderExpr("created_at DESC").Limit(limit)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if appID != "" {
		q = q.Where("app_id = ?", appID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list builds: %w", err)
	}
	return builds, nil
}

func (r *Repository) ListWithPipelineRun(ctx context.Context, since time.Time) ([]*domain.Build, error) {
	var builds []*domain.Build
	err := r.db.NewSelect().Model(&builds).
		Where("pipeline_run_id IS NOT NULL AND pipeline_run_id <> ''").
		Where("created_at > ?", since).
		OrderExpr("created_at ASC").
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("list builds with pipeline run: %w", err)
	}
	return builds, nil
}

func (r *Repository) SetJobName(ctx context.Context, id, jobName string) error {
	_, err := r.db.NewUpdate().TableExpr("builds").Set("job_name = ?", jobName).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("set job name: %w", err)
	}
	return nil
}

func (r *Repository) SetPipelineRunID(ctx context.Context, id, pipelineRunID string) error {
	_, err := r.db.NewUpdate().TableExpr("builds").Set("pipeline_run_id = ?", pipelineRunID).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("set pipeline run id: %w", err)
	}
	return nil
}

func (r *Repository) SetCommit(ctx context.Context, id, commit string) error {
	_, err := r.db.NewUpdate().TableExpr("builds").Set("commit = ?", commit).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("set commit: %w", err)
	}
	return nil
}

func (r *Repository) UpdateStatus(ctx context.Context, id string, status domain.BuildStatus, imageRef, errMsg string) error {
	q := r.db.NewUpdate().TableExpr("builds").Set("status = ?", status).Where("id = ?", id)
	if errMsg != "" {
		q = q.Set("error = ?", errMsg)
	}
	if imageRef != "" {
		q = q.Set("image_ref = ?", imageRef)
	}
	if domain.IsTerminal(status) {
		q = q.Set("finished_at = NOW()")
	}
	if _, err := q.Exec(ctx); err != nil {
		return fmt.Errorf("update build status: %w", err)
	}
	return nil
}

func (r *Repository) CreateBuildConfig(ctx context.Context, cfg *domain.BuildConfig) error {
	_, err := r.db.NewInsert().Model(cfg).Exec(ctx)
	if err != nil {
		return fmt.Errorf("insert build config: %w", err)
	}
	return nil
}

// FindBuildConfigByRepository is deliberately unscoped -- a webhook has no
// tenant context, only a repository path -- mirrors cicd-gateway's
// FindPipelineByRepository exactly, including nil,nil for "not
// registered" rather than an error.
func (r *Repository) FindBuildConfigByRepository(ctx context.Context, repository, branch string) (*domain.BuildConfig, error) {
	cfg := new(domain.BuildConfig)
	err := r.db.NewSelect().Model(cfg).Where("repository = ? AND branch = ?", repository, branch).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("find build config: %w", err)
	}
	return cfg, nil
}

// GetBuildConfig: same empty-tenantID-means-admin convention as List.
func (r *Repository) GetBuildConfig(ctx context.Context, tenantID, id string) (*domain.BuildConfig, error) {
	cfg := new(domain.BuildConfig)
	err := r.db.NewSelect().Model(cfg).Where("id = ? AND (? = '' OR tenant_id = ?)", id, tenantID, tenantID).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("build config not found")
		}
		return nil, fmt.Errorf("get build config: %w", err)
	}
	return cfg, nil
}

// ListBuildConfigs: an empty tenantID means "list across every tenant" --
// the only caller that ever passes one is a platform-admin JWT (a real
// tenant's own JWT always carries their own tenant_id, enforced upstream
// in kubeopera-api's BuildHandler), mirroring the same "$1 = '' OR ..."
// convention AppRepository.FindAll already uses for admin-vs-tenant
// listing. Previously this was an unconditional "tenant_id = ?", so an
// admin caller silently matched zero rows (only the handful of legacy
// pre-Phase-6 rows with tenant_id = '') instead of seeing every tenant's
// configs.
func (r *Repository) ListBuildConfigs(ctx context.Context, tenantID string) ([]*domain.BuildConfig, error) {
	var configs []*domain.BuildConfig
	q := r.db.NewSelect().Model(&configs).OrderExpr("created_at DESC")
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("list build configs: %w", err)
	}
	return configs, nil
}

// DeleteBuildConfig: same empty-tenantID-means-admin convention as List,
// matching AppRepository.Delete's identical shape.
func (r *Repository) DeleteBuildConfig(ctx context.Context, tenantID, id string) error {
	_, err := r.db.NewDelete().Model((*domain.BuildConfig)(nil)).Where("id = ? AND (? = '' OR tenant_id = ?)", id, tenantID, tenantID).Exec(ctx)
	if err != nil {
		return fmt.Errorf("delete build config: %w", err)
	}
	return nil
}

func (r *Repository) SetBuildConfigGitSecret(ctx context.Context, id, secretName string) error {
	_, err := r.db.NewUpdate().TableExpr("build_configs").Set("git_secret_name = ?", secretName).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("set build config git secret: %w", err)
	}
	return nil
}

func (r *Repository) UpdateBuildConfigRegistration(ctx context.Context, id, appID, cloudSpaceID, dockerfilePath, buildContext, pipelineID string) error {
	_, err := r.db.NewUpdate().TableExpr("build_configs").
		Set("app_id = ?", appID).
		Set("cloud_space_id = ?", cloudSpaceID).
		Set("dockerfile_path = ?", dockerfilePath).
		Set("build_context = ?", buildContext).
		Set("pipeline_id = ?", pipelineID).
		Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("update build config registration: %w", err)
	}
	return nil
}

// ─── Pipeline executions (engine=argo runs) ──────────────────────────────────

func (r *Repository) CreateExecution(ctx context.Context, e *domain.PipelineExecution) error {
	_, err := r.db.NewInsert().Model(e).Exec(ctx)
	return err
}

// GetExecution returns (nil, nil) when no execution exists for runID.
func (r *Repository) GetExecution(ctx context.Context, runID string) (*domain.PipelineExecution, error) {
	e := &domain.PipelineExecution{}
	err := r.db.NewSelect().Model(e).Where("run_id = ?", runID).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get execution %s: %w", runID, err)
	}
	return e, nil
}

func (r *Repository) ListActiveExecutions(ctx context.Context, tenantID string) ([]*domain.PipelineExecution, error) {
	var out []*domain.PipelineExecution
	err := r.db.NewSelect().Model(&out).
		Where("tenant_id = ?", tenantID).
		Where("status IN (?)", bun.List([]string{domain.RunQueued, domain.RunRunning})).
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active executions: %w", err)
	}
	return out, nil
}

func (r *Repository) UpdateExecution(ctx context.Context, e *domain.PipelineExecution) error {
	_, err := r.db.NewUpdate().Model(e).
		Column("workflow_name", "image_digest", "deploy_generations", "gitops_deploys", "status", "finished_at").
		WherePK().Exec(ctx)
	return err
}
