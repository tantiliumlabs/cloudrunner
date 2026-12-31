package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// withEnvironments loads a pipeline's environments in position order.
func withEnvironments(q *bun.SelectQuery) *bun.SelectQuery {
	return q.Relation("Environments", func(q *bun.SelectQuery) *bun.SelectQuery {
		return q.OrderExpr("position ASC")
	})
}

// Repository implements ports.PipelineRepository using bun ORM.
type Repository struct {
	db *bun.DB
}

// NewRepository creates a Repository.
func NewRepository(db *bun.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) CreatePipeline(ctx context.Context, p *domain.Pipeline) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(p).Returning("id").Exec(ctx); err != nil {
			return err
		}
		return insertEnvironments(ctx, tx, p.ID, p.Environments)
	})
}

func insertEnvironments(ctx context.Context, db bun.IDB, pipelineID string, envs []domain.PipelineEnvironment) error {
	for i := range envs {
		envs[i].ID = ""
		envs[i].PipelineID = pipelineID
		envs[i].Position = i
		if envs[i].ApproverUserIDs == nil {
			envs[i].ApproverUserIDs = []string{}
		}
	}
	if len(envs) == 0 {
		return nil
	}
	_, err := db.NewInsert().Model(&envs).ExcludeColumn("id").Exec(ctx)
	return err
}

func (r *Repository) ReplaceEnvironments(ctx context.Context, pipelineID string, envs []domain.PipelineEnvironment) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewDelete().TableExpr("pipeline_environments").Where("pipeline_id = ?", pipelineID).Exec(ctx); err != nil {
			return err
		}
		return insertEnvironments(ctx, tx, pipelineID, envs)
	})
}

func (r *Repository) UpdatePipeline(ctx context.Context, p *domain.Pipeline) error {
	_, err := r.db.NewUpdate().Model(p).ExcludeColumn("webhook_secret_enc").WherePK().Exec(ctx)
	if err != nil {
		return fmt.Errorf("update pipeline %s: %w", p.ID, err)
	}
	return nil
}

// GetPipeline enforces tenant ownership in the query itself -- a pipeline
// belonging to another tenant returns the same "not found" error as one
// that doesn't exist, never a distinguishable 403. Empty tenantID means
// "admin caller, any tenant" -- the same convention ListPipelines/
// DeletePipeline already use. This was previously an unconditional
// "tenant_id = ?", which silently 404'd for every admin caller (tenantID
// always empty for a platform-admin JWT): kubeopera-api's PipelineHandler.
// ListRuns calls this exact method first, as an ownership pre-check, before
// ever forwarding the runs request -- so this one gap made every admin
// view of a pipeline's run history render as "no runs yet" regardless of
// how many runs actually existed.
func (r *Repository) GetPipeline(ctx context.Context, tenantID, id string) (*domain.Pipeline, error) {
	p := &domain.Pipeline{}
	err := withEnvironments(r.db.NewSelect().Model(p)).Where("pipeline.id = ? AND (? = '' OR pipeline.tenant_id = ?)", id, tenantID, tenantID).Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("get pipeline %s: %w", id, err)
	}
	return p, nil
}

// GetPipelineUnscoped is for PipelineTokenAuth only -- see the port
// interface doc.
func (r *Repository) GetPipelineUnscoped(ctx context.Context, id string) (*domain.Pipeline, error) {
	p := &domain.Pipeline{}
	err := withEnvironments(r.db.NewSelect().Model(p)).Where("pipeline.id = ?", id).Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("get pipeline %s: %w", id, err)
	}
	return p, nil
}

// ListPipelinesByRepository: see the port doc. Same in-Go normalized
// comparison as FindPipelineByRepository.
func (r *Repository) ListPipelinesByRepository(ctx context.Context, repository string) ([]*domain.Pipeline, error) {
	target := domain.NormalizeRepository(repository)
	var pipelines []*domain.Pipeline
	if err := withEnvironments(r.db.NewSelect().Model(&pipelines)).OrderExpr("pipeline.created_at ASC").Scan(ctx); err != nil {
		return nil, fmt.Errorf("list pipelines for repository lookup: %w", err)
	}
	var out []*domain.Pipeline
	for _, p := range pipelines {
		if domain.NormalizeRepository(p.Repository) == target {
			out = append(out, p)
		}
	}
	return out, nil
}

// FindPipelineByRepository looks up a registered Pipeline whose repository
// matches, once both sides are normalized to bare "owner/repo" form (see
// domain.NormalizeRepository) -- used to link an incoming webhook event to
// the Pipeline it belongs to. Compares in Go rather than in the SQL WHERE
// clause since already-registered pipelines may have been stored before
// normalization existed (e.g. a full URL) and still need to match.
// Returns (nil, nil), not an error, when no pipeline is registered for
// that repository: that's a normal "nobody registered this repo" case,
// not a failure.
func (r *Repository) FindPipelineByRepository(ctx context.Context, repository string) (*domain.Pipeline, error) {
	target := domain.NormalizeRepository(repository)
	var pipelines []*domain.Pipeline
	if err := r.db.NewSelect().Model(&pipelines).Scan(ctx); err != nil {
		return nil, fmt.Errorf("list pipelines for repository lookup: %w", err)
	}
	for _, p := range pipelines {
		// engine=argo pipelines are matched by their own webhook secret
		// (ListPipelinesByRepository), never by this first-match lookup.
		if p.Engine == domain.EngineArgo {
			continue
		}
		if domain.NormalizeRepository(p.Repository) == target {
			return p, nil
		}
	}
	return nil, nil
}

// ListPipelines: an empty tenantID means "list across every tenant" -- the
// only caller that ever passes one is a platform-admin JWT (a real
// tenant's own JWT always carries their own tenant_id, enforced upstream
// in kubeopera-api's PipelineHandler). Previously this was an
// unconditional "tenant_id = ?", so an admin caller (the platform
// Pipelines/Build Configs pages) silently matched zero rows instead of
// seeing every tenant's pipelines.
func (r *Repository) ListPipelines(ctx context.Context, tenantID, clusterID string, page, limit int) ([]*domain.Pipeline, error) {
	var ps []*domain.Pipeline
	q := withEnvironments(r.db.NewSelect().Model(&ps)).OrderExpr("pipeline.created_at DESC").Limit(limit).Offset((page - 1) * limit)
	if tenantID != "" {
		q = q.Where("pipeline.tenant_id = ?", tenantID)
	}
	if clusterID != "" {
		q = q.Where("pipeline.cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	return ps, nil
}

// DeletePipeline: same empty-tenantID-means-admin convention as List.
func (r *Repository) DeletePipeline(ctx context.Context, tenantID, id string) error {
	_, err := r.db.NewDelete().TableExpr("pipelines").Where("id = ? AND (? = '' OR tenant_id = ?)", id, tenantID, tenantID).Exec(ctx)
	return err
}

func (r *Repository) CreateRun(ctx context.Context, run *domain.PipelineRun) error {
	_, err := r.db.NewInsert().Model(run).Exec(ctx)
	return err
}

func (r *Repository) GetRun(ctx context.Context, id string) (*domain.PipelineRun, error) {
	run := &domain.PipelineRun{}
	err := r.db.NewSelect().Model(run).Where("pipeline_run.id = ?", id).
		Relation("Stages", orderStages).
		Relation("Approvals", func(q *bun.SelectQuery) *bun.SelectQuery { return q.OrderExpr("created_at ASC") }).
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("get run %s: %w", id, err)
	}
	return run, nil
}

// FindRunByCommit returns the most recent run for pipelineID+commit, or
// (nil, nil) if none exists yet.
func (r *Repository) FindRunByCommit(ctx context.Context, pipelineID, commit string) (*domain.PipelineRun, error) {
	run := &domain.PipelineRun{}
	err := r.db.NewSelect().Model(run).
		Where("pipeline_id = ? AND commit = ?", pipelineID, commit).
		OrderExpr("started_at DESC").
		Limit(1).
		Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("find run by commit: %w", err)
	}
	return run, nil
}

func (r *Repository) ListRunsByCommit(ctx context.Context, tenantID, repository, commit string) ([]*domain.PipelineRun, error) {
	var runs []*domain.PipelineRun
	err := r.db.NewSelect().Model(&runs).
		Where("pipeline_id IN (SELECT id FROM pipelines WHERE tenant_id = ? AND repository = ?)", tenantID, repository).
		Where("commit = ?", commit).
		OrderExpr("started_at DESC").
		Limit(500).
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("list runs by commit: %w", err)
	}
	return runs, nil
}

func (r *Repository) ListRunsByPipeline(ctx context.Context, pipelineID string, limit int) ([]*domain.PipelineRun, error) {
	var runs []*domain.PipelineRun
	err := r.db.NewSelect().Model(&runs).
		Where("pipeline_id = ?", pipelineID).
		Relation("Stages", orderStages).
		OrderExpr("started_at DESC").
		Limit(limit).
		Scan(ctx)
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// LatestRuns: the newest run per pipeline (DISTINCT ON, served by
// idx_pipeline_runs_pipeline), then those runs with their stages.
func (r *Repository) LatestRuns(ctx context.Context, pipelineIDs []string) ([]*domain.PipelineRun, error) {
	if len(pipelineIDs) == 0 {
		return nil, nil
	}
	var runs []*domain.PipelineRun
	err := r.db.NewSelect().Model(&runs).
		Where(`pipeline_run.id IN (
			SELECT DISTINCT ON (pipeline_id) id FROM pipeline_runs
			WHERE pipeline_id IN (?) ORDER BY pipeline_id, started_at DESC)`, bun.List(pipelineIDs)).
		Relation("Stages", orderStages).
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest runs: %w", err)
	}
	return runs, nil
}

// isTerminalStatus reports whether status is an end state -- finished_at/
// duration_secs should only ever be stamped once, on the transition into
// one of these, never on an intermediate "running" report (the bug this
// fixes: every call used to stamp finished_at unconditionally, so a real
// CI integration reporting "running" partway through a job would make the
// run look instantly finished).
func isTerminalStatus(status domain.RunStatus) bool {
	return status == domain.StatusSuccess || status == domain.StatusFailed || status == domain.StatusCancelled
}

func orderStages(q *bun.SelectQuery) *bun.SelectQuery {
	return q.OrderExpr("position ASC, started_at ASC NULLS LAST")
}

// stageUpsertSet lists every column a reporter can send, so a later report
// never drops what an earlier one set (log_url/error_message/... and
// started_at were each lost this way before). A report without a start
// time keeps the stored one, and a "queued" report never moves a stage
// that has already started back to queued -- a watcher resumed after the
// build pod is gone sends exactly that.
const stageUpsertSet = "status = CASE WHEN EXCLUDED.status = 'queued' AND stage_run.status <> 'queued' THEN stage_run.status ELSE EXCLUDED.status END, " +
	"started_at = COALESCE(EXCLUDED.started_at, stage_run.started_at), log_url = EXCLUDED.log_url, error_message = EXCLUDED.error_message, " +
	"log_excerpt = EXCLUDED.log_excerpt, exit_code = EXCLUDED.exit_code, position = EXCLUDED.position, kind = EXCLUDED.kind, environment = EXCLUDED.environment"

// closeOpenStages settles the stages a finished run left open, so a run
// that ended never shows a stage still spinning. Stages that never started
// are skipped (or cancelled with the run); stages that were going take the
// run's outcome. Mirrors build-service's Argo mapping
// (pipeline_run_mapping.go), except that a successful run marks its
// in-flight stages success rather than failed.
const closeOpenStages = `
	UPDATE stage_runs SET
		status = CASE
			WHEN ?::text = 'cancelled' THEN 'cancelled'
			WHEN status = 'queued' THEN 'skipped'
			ELSE ?::text
		END,
		finished_at = COALESCE(finished_at, ?)
	WHERE pipeline_run_id = ? AND status IN ('queued', 'running', 'awaiting_approval')`

func (r *Repository) UpdateRun(ctx context.Context, id string, u domain.RunUpdate) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		q := tx.NewUpdate().TableExpr("pipeline_runs").Where("id = ?", id)
		set := false
		terminal := isTerminalStatus(u.Status)
		// A late report can say when the run really ended, so a run
		// resolved days later doesn't get a days-long duration.
		finished := time.Now()
		if u.FinishedAt != nil {
			finished = *u.FinishedAt
		}
		if u.Status != "" {
			q = q.Set("status = ?", u.Status)
			set = true
			if terminal {
				// Stamped once, on the transition into a terminal status --
				// a repeated terminal report keeps the original finish time.
				q = q.Set("finished_at = COALESCE(finished_at, ?)", finished).
					Set("duration_secs = COALESCE(duration_secs, GREATEST(0, EXTRACT(EPOCH FROM (?::timestamptz - started_at)))::int)", finished)
			}
		}
		for col, v := range map[string]string{
			"commit":        u.Commit,
			"author":        u.Author,
			"message":       u.Message,
			"workflow_name": u.WorkflowName,
			"image_ref":     u.ImageRef,
			"image_digest":  u.ImageDigest,
			"status_reason": u.StatusReason,
		} {
			if v != "" {
				q = q.Set("? = ?", bun.Ident(col), v)
				set = true
			}
		}
		if set {
			if _, err := q.Exec(ctx); err != nil {
				return err
			}
		}

		for i := range u.Stages {
			u.Stages[i].PipelineRunID = id
			u.Stages[i].ID = ""
			insertQ := tx.NewInsert().Model(&u.Stages[i]).ExcludeColumn("id").
				On("CONFLICT (pipeline_run_id, name) DO UPDATE")
			if isTerminalStatus(u.Stages[i].Status) || u.Stages[i].Status == domain.StatusSkipped {
				insertQ = insertQ.Set(stageUpsertSet + ", finished_at = COALESCE(EXCLUDED.finished_at, stage_run.finished_at, NOW())")
			} else {
				insertQ = insertQ.Set(stageUpsertSet)
			}
			if _, err := insertQ.Exec(ctx); err != nil {
				return fmt.Errorf("upsert stage: %w", err)
			}
		}

		if terminal {
			if _, err := tx.NewRaw(closeOpenStages, string(u.Status), string(u.Status), finished, id).Exec(ctx); err != nil {
				return fmt.Errorf("close open stages: %w", err)
			}
		}
		return nil
	})
}

func (r *Repository) CreateApproval(ctx context.Context, a *domain.StageApproval) error {
	_, err := r.db.NewInsert().Model(a).ExcludeColumn("id").Returning("id").Exec(ctx)
	return err
}

func (r *Repository) ListPendingApprovals(ctx context.Context) ([]ports.PendingApproval, error) {
	type row struct {
		RunID        string    `bun:"run_id"`
		PipelineID   string    `bun:"pipeline_id"`
		TenantID     string    `bun:"tenant_id"`
		Environment  string    `bun:"environment"`
		WaitingSince time.Time `bun:"waiting_since"`
		TimeoutHours int       `bun:"timeout_hours"`
	}
	var rows []row
	err := r.db.NewRaw(`
		SELECT pr.id AS run_id, p.id AS pipeline_id, p.tenant_id AS tenant_id,
		       sr.environment AS environment,
		       COALESCE(sr.started_at, pr.started_at) AS waiting_since,
		       COALESCE(pe.approval_timeout_hours, 72) AS timeout_hours
		FROM stage_runs sr
		JOIN pipeline_runs pr ON pr.id = sr.pipeline_run_id
		JOIN pipelines p ON p.id = pr.pipeline_id
		LEFT JOIN pipeline_environments pe ON pe.pipeline_id = p.id AND pe.name = sr.environment
		WHERE sr.kind = ? AND sr.status = ?
		  AND pr.status NOT IN (?, ?, ?)`,
		domain.StageKindApproval, domain.StatusAwaitingApproval,
		domain.StatusSuccess, domain.StatusFailed, domain.StatusCancelled,
	).Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}
	out := make([]ports.PendingApproval, 0, len(rows))
	for _, r := range rows {
		out = append(out, ports.PendingApproval(r))
	}
	return out, nil
}

// summaryRow is one status group of a run summary query. dur_sum and
// dur_count only cover finished success/failed runs.
type summaryRow struct {
	Status   string
	Count    int
	DurSum   int64
	DurCount int
}

// summarize folds per-status rows into a RunSummary. The average duration
// is computed across all groups (sum of durations / number of timed runs);
// it used to take whichever group's AVG happened to come last, so it could
// report e.g. only the failed runs' average.
func summarize(rows []summaryRow) *domain.RunSummary {
	s := &domain.RunSummary{}
	var durSum int64
	var durCount int
	for _, r := range rows {
		switch domain.RunStatus(r.Status) {
		case domain.StatusSuccess:
			s.Successful = r.Count
		case domain.StatusFailed:
			s.Failed = r.Count
		case domain.StatusRunning, domain.StatusAwaitingApproval:
			s.Running += r.Count
		}
		s.TotalRuns += r.Count
		durSum += r.DurSum
		durCount += r.DurCount
	}
	if durCount > 0 {
		s.AvgDuration = float64(durSum) / float64(durCount)
	}
	if s.TotalRuns > 0 {
		s.SuccessRate = float64(s.Successful) / float64(s.TotalRuns) * 100
	}
	return s
}

// GetTenantRunSummary aggregates run statistics across a tenant's own
// pipelines only -- joins to pipelines to enforce that scope, replacing
// the earlier hardcoded cluster_id='default' aggregate that had no tenant
// concept at all.
// GetTenantRunSummary: an empty tenantID means "summarize across every
// tenant" -- same admin convention as ListPipelines.
func (r *Repository) GetTenantRunSummary(ctx context.Context, tenantID string) (*domain.RunSummary, error) {
	var rows []summaryRow
	err := r.db.NewRaw(`
		SELECT pr.status AS status,
		       COUNT(*) AS count,
		       COALESCE(SUM(pr.duration_secs) FILTER (WHERE pr.status IN ('success','failed')), 0) AS dur_sum,
		       COUNT(pr.duration_secs) FILTER (WHERE pr.status IN ('success','failed')) AS dur_count
		FROM pipeline_runs pr
		JOIN pipelines p ON p.id = pr.pipeline_id
		WHERE (? = '' OR p.tenant_id = ?)
		  AND pr.started_at > NOW() - INTERVAL '7 days'
		GROUP BY pr.status`,
		tenantID, tenantID,
	).Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}

	s := summarize(rows)
	s.TenantID = tenantID
	return s, nil
}

// GetPipelineRunSummary mirrors GetTenantRunSummary exactly, scoped to a
// single pipeline instead of a tenant's whole set, and with no rolling
// time window -- see PipelineService.GetPipelineRunSummary for why.
func (r *Repository) GetPipelineRunSummary(ctx context.Context, pipelineID string) (*domain.RunSummary, error) {
	var rows []summaryRow
	err := r.db.NewRaw(`
		SELECT pr.status AS status,
		       COUNT(*) AS count,
		       COALESCE(SUM(pr.duration_secs) FILTER (WHERE pr.status IN ('success','failed')), 0) AS dur_sum,
		       COUNT(pr.duration_secs) FILTER (WHERE pr.status IN ('success','failed')) AS dur_count
		FROM pipeline_runs pr
		WHERE pr.pipeline_id = ?
		GROUP BY pr.status`,
		pipelineID,
	).Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}

	s := summarize(rows)
	return s, nil
}
