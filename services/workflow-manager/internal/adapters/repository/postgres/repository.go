// Package postgres implements every repository port on bun.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// RunsChannel is the NOTIFY channel run changes are published on.
const RunsChannel = "workflow_runs"

type Repository struct {
	db *bun.DB
}

func NewRepository(db *bun.DB) *Repository { return &Repository{db: db} }

// ---- runs -----------------------------------------------------------------

var runUpdateColumns = []string{
	"region", "provider", "uid", "tenant_id", "source", "data_pipeline_id", "data_pipeline_version",
	"template_ref", "cron_workflow", "phase", "message", "progress", "shutdown", "started_at",
	"finished_at", "parameters", "labels", "dag_snapshot", "resources_duration", "deleted_from_cluster_at", "updated_at",
}

func (r *Repository) UpsertRun(ctx context.Context, rec *domain.WorkflowRecord) error {
	rec.UpdatedAt = time.Now()
	rec.DeletedFromClusterAt = nil
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		q := tx.NewInsert().Model(rec).ExcludeColumn("id", "created_at").
			On("CONFLICT (cluster_id, namespace, name) DO UPDATE")
		for _, c := range runUpdateColumns {
			q = q.Set(c + " = EXCLUDED." + c)
		}
		if _, err := q.Returning("id, created_at").Exec(ctx); err != nil {
			return fmt.Errorf("upsert run %s/%s: %w", rec.Namespace, rec.Name, err)
		}
		return notify(ctx, tx, rec)
	})
}

func notify(ctx context.Context, tx bun.Tx, rec *domain.WorkflowRecord) error {
	payload, err := json.Marshal(rec.Event())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", RunsChannel, string(payload))
	return err
}

func (r *Repository) MarkRunDeleted(ctx context.Context, clusterID, namespace, name, uid string, at time.Time) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		rec := new(domain.WorkflowRecord)
		q := tx.NewUpdate().Model(rec).
			Set("deleted_from_cluster_at = ?", at).Set("updated_at = ?", at).
			Where("cluster_id = ?", clusterID).Where("namespace = ?", namespace).Where("name = ?", name).
			Where("deleted_from_cluster_at IS NULL")
		if uid != "" {
			q = q.Where("uid = ?", uid)
		}
		res, err := q.Returning("*").Exec(ctx)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return notify(ctx, tx, rec)
	})
}

func (r *Repository) GetRun(ctx context.Context, clusterID, namespace, name string) (*domain.WorkflowRecord, error) {
	rec := new(domain.WorkflowRecord)
	err := r.db.NewSelect().Model(rec).
		Where("cluster_id = ?", clusterID).Where("namespace = ?", namespace).Where("name = ?", name).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// applyScope restricts a query to what scope may see. Admin is the only
// way to see everything; a tenant scope always has a tenant ID (see
// domain.NewScope), so this never degrades to "no restriction".
func applyScope(q *bun.SelectQuery, scope domain.Scope) *bun.SelectQuery {
	if scope.Admin {
		return q
	}
	return q.WhereGroup(" AND ", func(q *bun.SelectQuery) *bun.SelectQuery {
		q = q.Where("tenant_id = ?", scope.TenantID)
		for _, g := range scope.Grants {
			q = q.WhereOr("(cluster_id = ? AND namespace = ?)", g.ClusterID, g.Namespace)
		}
		return q
	})
}

func applyFilter(q *bun.SelectQuery, f domain.RunFilter, withSince bool) *bun.SelectQuery {
	if f.ClusterID != "" {
		q = q.Where("cluster_id = ?", f.ClusterID)
	}
	if f.Region != "" {
		q = q.Where("region = ?", f.Region)
	}
	if f.Provider != "" {
		q = q.Where("provider = ?", f.Provider)
	}
	if f.Namespace != "" {
		q = q.Where("namespace = ?", f.Namespace)
	}
	if len(f.Phases) > 0 {
		q = q.Where("phase IN (?)", bun.List(f.Phases))
	}
	if f.Source != "" {
		q = q.Where("source = ?", f.Source)
	}
	if f.TemplateRef != "" {
		q = q.Where("template_ref = ?", f.TemplateRef)
	}
	if f.DataPipelineID != "" {
		q = q.Where("data_pipeline_id = ?", f.DataPipelineID)
	}
	if s := strings.TrimSpace(f.Query); s != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
		q = q.WhereGroup(" AND ", func(q *bun.SelectQuery) *bun.SelectQuery {
			return q.Where("name ILIKE ?", like).WhereOr("template_ref ILIKE ?", like).WhereOr("namespace ILIKE ?", like)
		})
	}
	if withSince && f.Since != nil {
		q = q.Where("COALESCE(started_at, created_at) >= ?", *f.Since)
	}
	return q
}

func (r *Repository) ListRuns(ctx context.Context, scope domain.Scope, f domain.RunFilter) ([]domain.WorkflowRecord, int, error) {
	var rows []domain.WorkflowRecord
	q := r.db.NewSelect().Model(&rows).ExcludeColumn("dag_snapshot", "parameters", "labels")
	q = applyFilter(applyScope(q, scope), f, true)
	total, err := q.OrderExpr("COALESCE(started_at, created_at) DESC, id").
		Limit(f.Limit).Offset((f.Page - 1) * f.Limit).ScanAndCount(ctx)
	if err != nil {
		return nil, 0, err
	}
	if rows == nil {
		rows = []domain.WorkflowRecord{}
	}
	return rows, total, nil
}

func (r *Repository) Summary(ctx context.Context, scope domain.Scope, f domain.RunFilter) (domain.RunSummary, error) {
	var byPhase []struct {
		Phase string `bun:"phase"`
		N     int    `bun:"n"`
	}
	q := r.db.NewSelect().TableExpr("workflow_runs").ColumnExpr("phase").ColumnExpr("count(*) AS n")
	f.Phases = nil
	q = applyFilter(applyScope(q, scope), f, true).GroupExpr("phase")
	if err := q.Scan(ctx, &byPhase); err != nil {
		return domain.RunSummary{}, err
	}
	s := domain.RunSummary{ByCluster: map[string]int{}}
	for _, p := range byPhase {
		s.Total += p.N
		switch p.Phase {
		case domain.PhaseRunning:
			s.Running += p.N
		case domain.PhasePending:
			s.Pending += p.N
		case domain.PhaseSucceeded:
			s.Succeeded += p.N
		case domain.PhaseFailed, domain.PhaseError:
			s.Failed += p.N
		}
	}
	if done := s.Succeeded + s.Failed; done > 0 {
		s.SuccessRate = float64(s.Succeeded) * 100 / float64(done)
	}

	// Failed in the last 24h ignores the window filter: it's the
	// dashboards' alert signal, the same whatever range the list shows.
	fq := r.db.NewSelect().TableExpr("workflow_runs").
		Where("phase IN (?)", bun.List([]string{domain.PhaseFailed, domain.PhaseError})).
		Where("COALESCE(finished_at, updated_at) >= ?", time.Now().Add(-24*time.Hour))
	fq = applyFilter(applyScope(fq, scope), f, false)
	n, err := fq.Count(ctx)
	if err != nil {
		return s, err
	}
	s.Failed24h = n

	var byCluster []struct {
		ClusterID string `bun:"cluster_id"`
		N         int    `bun:"n"`
	}
	cq := r.db.NewSelect().TableExpr("workflow_runs").ColumnExpr("cluster_id").ColumnExpr("count(*) AS n")
	cq = applyFilter(applyScope(cq, scope), f, true).GroupExpr("cluster_id")
	if err := cq.Scan(ctx, &byCluster); err != nil {
		return s, err
	}
	for _, c := range byCluster {
		s.ByCluster[c.ClusterID] = c.N
	}
	return s, nil
}

func (r *Repository) PruneRuns(ctx context.Context, finishedBefore time.Time) (int, error) {
	res, err := r.db.NewDelete().TableExpr("workflow_runs").
		Where("deleted_from_cluster_at IS NOT NULL").
		Where("COALESCE(finished_at, updated_at) < ?", finishedBefore).Exec(ctx)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ---- clusters ---------------------------------------------------------------

func (r *Repository) UpsertCluster(ctx context.Context, c *domain.WorkflowCluster) error {
	c.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(c).
		On("CONFLICT (cluster_id) DO UPDATE").
		Set("name = EXCLUDED.name").Set("provider = EXCLUDED.provider").Set("region = EXCLUDED.region").
		Set("is_host = EXCLUDED.is_host").Set("argo_detected = EXCLUDED.argo_detected").
		Set("argo_server_ref = EXCLUDED.argo_server_ref").Set("watching = EXCLUDED.watching").
		Set("error = EXCLUDED.error").Set("last_synced_at = EXCLUDED.last_synced_at").
		Set("updated_at = EXCLUDED.updated_at").Exec(ctx)
	return err
}

func (r *Repository) ListClusters(ctx context.Context) ([]domain.WorkflowCluster, error) {
	var out []domain.WorkflowCluster
	err := r.db.NewSelect().Model(&out).OrderExpr("is_host DESC, name").Scan(ctx)
	if out == nil {
		out = []domain.WorkflowCluster{}
	}
	return out, err
}

func (r *Repository) DeleteClustersExcept(ctx context.Context, keep []string) error {
	q := r.db.NewDelete().TableExpr("workflow_clusters")
	if len(keep) > 0 {
		q = q.Where("cluster_id NOT IN (?)", bun.List(keep))
	} else {
		q = q.Where("TRUE")
	}
	_, err := q.Exec(ctx)
	return err
}

func (r *Repository) RenameCluster(ctx context.Context, from, to string) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// A run already recorded under the new id wins over its stale copy.
		if _, err := tx.ExecContext(ctx, `DELETE FROM workflow_runs o WHERE o.cluster_id = ? AND EXISTS (
			SELECT 1 FROM workflow_runs n WHERE n.cluster_id = ? AND n.namespace = o.namespace AND n.name = o.name)`, from, to); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_runs SET cluster_id = ? WHERE cluster_id = ?`, to, from); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_actions SET cluster_id = ? WHERE cluster_id = ?`, to, from); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workflow_access_grants o WHERE o.cluster_id = ? AND EXISTS (
			SELECT 1 FROM workflow_access_grants n WHERE n.cluster_id = ? AND n.tenant_id = o.tenant_id AND n.namespace = o.namespace)`, from, to); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_access_grants SET cluster_id = ? WHERE cluster_id = ?`, to, from); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM workflow_clusters WHERE cluster_id = ?`, from)
		return err
	})
}

// ---- actions & grants ---------------------------------------------------------

func (r *Repository) CreateAction(ctx context.Context, a *domain.WorkflowAction) error {
	_, err := r.db.NewInsert().Model(a).Returning("id, created_at").Exec(ctx)
	return err
}

func (r *Repository) ListActions(ctx context.Context, clusterID, namespace, name string, limit int) ([]domain.WorkflowAction, error) {
	var out []domain.WorkflowAction
	err := r.db.NewSelect().Model(&out).
		Where("cluster_id = ?", clusterID).Where("namespace = ?", namespace).Where("name = ?", name).
		OrderExpr("created_at DESC").Limit(limit).Scan(ctx)
	return out, err
}

func (r *Repository) ListGrants(ctx context.Context, tenantID string) ([]domain.AccessGrant, error) {
	var out []domain.AccessGrant
	q := r.db.NewSelect().Model(&out).OrderExpr("tenant_id, cluster_id, namespace")
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.Scan(ctx)
	if out == nil {
		out = []domain.AccessGrant{}
	}
	return out, err
}

func (r *Repository) CreateGrant(ctx context.Context, g *domain.AccessGrant) error {
	_, err := r.db.NewInsert().Model(g).Returning("id, created_at").Exec(ctx)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: this grant already exists", domain.ErrConflict)
	}
	return err
}

func (r *Repository) DeleteGrant(ctx context.Context, id string) error {
	res, err := r.db.NewDelete().TableExpr("workflow_access_grants").Where("id = ?", id).Exec(ctx)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: grant %s", domain.ErrNotFound, id)
	}
	return nil
}

// ---- data pipelines ---------------------------------------------------------

func (r *Repository) CreatePipeline(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(p).Returning("id, created_at, updated_at").Exec(ctx); err != nil {
			return err
		}
		v.PipelineID = p.ID
		_, err := tx.NewInsert().Model(v).Returning("id, created_at").Exec(ctx)
		return err
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: a data pipeline named %q already exists", domain.ErrConflict, p.Name)
	}
	return err
}

func (r *Repository) UpdatePipeline(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	p.UpdatedAt = time.Now()
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if v != nil {
			v.PipelineID = p.ID
			if _, err := tx.NewInsert().Model(v).Returning("id, created_at").Exec(ctx); err != nil {
				return err
			}
		}
		_, err := tx.NewUpdate().Model(p).ExcludeColumn("id", "tenant_id", "name", "type", "namespace", "created_by", "created_at").
			WherePK().Exec(ctx)
		return err
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: the pipeline was changed concurrently, reload and try again", domain.ErrConflict)
	}
	return err
}

func (r *Repository) GetPipeline(ctx context.Context, tenantID, id string) (*domain.DataPipeline, error) {
	p := new(domain.DataPipeline)
	q := r.db.NewSelect().Model(p).Where("id = ?", id)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
		return nil, nil
	}
	return p, err
}

func (r *Repository) FindPipelineByName(ctx context.Context, tenantID, name string) (*domain.DataPipeline, error) {
	p := new(domain.DataPipeline)
	err := r.db.NewSelect().Model(p).Where("tenant_id = ?", tenantID).Where("name = ?", name).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (r *Repository) ListPipelines(ctx context.Context, tenantID string) ([]domain.DataPipeline, error) {
	var out []domain.DataPipeline
	q := r.db.NewSelect().Model(&out).OrderExpr("name")
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.Scan(ctx)
	return out, err
}

func (r *Repository) DeletePipeline(ctx context.Context, tenantID, id string) error {
	_, err := r.db.NewDelete().TableExpr("data_pipelines").Where("id = ?", id).Where("tenant_id = ?", tenantID).Exec(ctx)
	return err
}

func (r *Repository) ListVersions(ctx context.Context, pipelineID string) ([]domain.DataPipelineVersion, error) {
	var out []domain.DataPipelineVersion
	err := r.db.NewSelect().Model(&out).Where("pipeline_id = ?", pipelineID).OrderExpr("version DESC").Scan(ctx)
	if out == nil {
		out = []domain.DataPipelineVersion{}
	}
	return out, err
}

func (r *Repository) GetVersion(ctx context.Context, pipelineID string, version int) (*domain.DataPipelineVersion, error) {
	v := new(domain.DataPipelineVersion)
	err := r.db.NewSelect().Model(v).Where("pipeline_id = ?", pipelineID).Where("version = ?", version).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

func (r *Repository) ListGitPipelines(ctx context.Context) ([]domain.DataPipeline, error) {
	var out []domain.DataPipeline
	err := r.db.NewSelect().Model(&out).Where("source = ?", domain.SourceGit).OrderExpr("updated_at").Scan(ctx)
	return out, err
}

func (r *Repository) SetGitStatus(ctx context.Context, id string, status *domain.GitSyncStatus) error {
	_, err := r.db.NewUpdate().Model((*domain.DataPipeline)(nil)).Set("git_status = ?", status).Where("id = ?", id).Exec(ctx)
	return err
}

// ---- notifications --------------------------------------------------------------

func (r *Repository) ClaimNotification(ctx context.Context, runUID, channel string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO workflow_notifications (run_uid, channel) VALUES (?, ?) ON CONFLICT DO NOTHING`, runUID, channel)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (r *Repository) FinishNotification(ctx context.Context, runUID, channel, result, detail string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE workflow_notifications SET result = ?, detail = ? WHERE run_uid = ? AND channel = ?`, result, detail, runUID, channel)
	return err
}

// ---- namespaces & secrets -----------------------------------------------------

func (r *Repository) GetTenantNamespace(ctx context.Context, tenantID string) (*domain.TenantDataNamespace, error) {
	n := new(domain.TenantDataNamespace)
	err := r.db.NewSelect().Model(n).Where("tenant_id = ?", tenantID).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return n, err
}

func (r *Repository) UpsertTenantNamespace(ctx context.Context, n *domain.TenantDataNamespace) error {
	n.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(n).
		On("CONFLICT (tenant_id) DO UPDATE").
		Set("namespace = EXCLUDED.namespace").Set("storage_key_id = EXCLUDED.storage_key_id").Set("spec_version = EXCLUDED.spec_version").
		Set("status = EXCLUDED.status").Set("error = EXCLUDED.error").Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func (r *Repository) ListSecrets(ctx context.Context, tenantID string) ([]domain.DataSecret, error) {
	var out []domain.DataSecret
	err := r.db.NewSelect().Model(&out).Where("tenant_id = ?", tenantID).OrderExpr("name").Scan(ctx)
	return out, err
}

func (r *Repository) UpsertSecret(ctx context.Context, s *domain.DataSecret) error {
	s.UpdatedAt = time.Now()
	_, err := r.db.NewInsert().Model(s).
		On("CONFLICT (tenant_id, name) DO UPDATE").
		Set("keys = EXCLUDED.keys").Set("updated_at = EXCLUDED.updated_at").
		Returning("id, created_at").Exec(ctx)
	return err
}

func (r *Repository) DeleteSecret(ctx context.Context, tenantID, name string) error {
	_, err := r.db.NewDelete().TableExpr("data_secrets").Where("tenant_id = ?", tenantID).Where("name = ?", name).Exec(ctx)
	return err
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE=23505")
}

func isInvalidUUID(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE=22P02")
}
