package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type AppRunRepository struct {
	db *sql.DB
}

func NewAppRunRepository(db *sql.DB) *AppRunRepository {
	return &AppRunRepository{db: db}
}

const appRunColumns = `id, app_id, tenant_id, job_name, trigger_kind, triggered_by, status,
	started_at, finished_at, duration_ms, exit_code, reason, attempts, revision, running_at`

const (
	defaultAppRuns = 50
	maxAppRuns     = 200
)

func scanAppRun(row scanner) (*models.AppRun, error) {
	r := &models.AppRun{}
	var trigger, status string
	var finished, running sql.NullTime
	var duration sql.NullInt64
	var exit sql.NullInt32
	if err := row.Scan(&r.ID, &r.AppID, &r.TenantID, &r.JobName, &trigger, &r.TriggeredBy, &status,
		&r.StartedAt, &finished, &duration, &exit, &r.Reason, &r.Attempts, &r.Revision, &running); err != nil {
		return nil, err
	}
	r.Trigger, r.Status = models.RunTrigger(trigger), models.RunStatus(status)
	if running.Valid {
		r.RunningAt = &running.Time
	}
	if finished.Valid {
		r.FinishedAt = &finished.Time
	}
	if duration.Valid {
		r.DurationMS = &duration.Int64
	}
	if exit.Valid {
		code := int(exit.Int32)
		r.ExitCode = &code
	}
	return r, nil
}

func (r *AppRunRepository) Upsert(ctx context.Context, run *models.AppRun) (bool, error) {
	var finished bool
	err := r.db.QueryRowContext(ctx, fmt.Sprintf(`INSERT INTO app_runs (%s)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status, started_at = EXCLUDED.started_at, finished_at = EXCLUDED.finished_at,
			duration_ms = EXCLUDED.duration_ms, exit_code = EXCLUDED.exit_code, reason = EXCLUDED.reason,
			attempts = EXCLUDED.attempts, running_at = COALESCE(app_runs.running_at, EXCLUDED.running_at)
		WHERE app_runs.finished_at IS NULL
		RETURNING finished_at IS NOT NULL`, appRunColumns),
		run.ID, run.AppID, run.TenantID, run.JobName, string(run.Trigger), run.TriggeredBy, string(run.Status),
		run.StartedAt, run.FinishedAt, run.DurationMS, run.ExitCode, run.Reason, run.Attempts, run.Revision, run.RunningAt,
	).Scan(&finished)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // already finished: nothing changed
	}
	if err != nil {
		return false, fmt.Errorf("save run: %w", err)
	}
	return finished, nil
}

func (r *AppRunRepository) Find(ctx context.Context, tenantID, appID, runID string) (*models.AppRun, error) {
	run, err := scanAppRun(r.db.QueryRowContext(ctx, fmt.Sprintf(
		`SELECT %s FROM app_runs WHERE tenant_id = $1 AND app_id = $2 AND id = $3`, appRunColumns),
		tenantID, appID, runID))
	if err != nil {
		return nil, fmt.Errorf("find run: %w", err)
	}
	return run, nil
}

func (r *AppRunRepository) List(ctx context.Context, filter ports.AppRunFilter) ([]*models.AppRun, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultAppRuns
	}
	if limit > maxAppRuns {
		limit = maxAppRuns
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM app_runs
		WHERE tenant_id = $1 AND app_id = $2 AND ($3 = '' OR status = $3)
		ORDER BY started_at DESC LIMIT $4`, appRunColumns),
		filter.TenantID, filter.AppID, filter.Status, limit)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()
	runs := []*models.AppRun{}
	for rows.Next() {
		run, err := scanAppRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (r *AppRunRepository) RunsDuring(ctx context.Context, appIDs []string, from, to time.Time) ([]*models.AppRun, error) {
	if len(appIDs) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM app_runs
		WHERE app_id = ANY($1) AND started_at < $3 AND (finished_at IS NULL OR finished_at > $2)`, appRunColumns),
		pq.Array(appIDs), from.UTC(), to.UTC())
	if err != nil {
		return nil, fmt.Errorf("runs during: %w", err)
	}
	defer rows.Close()
	runs := []*models.AppRun{}
	for rows.Next() {
		run, err := scanAppRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
