package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/uptrace/bun"
)

// Repository implements ports.Repository using bun ORM.
type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

// ─── Incidents ────────────────────────────────────────────────────────────────

func (r *Repository) SaveIncident(ctx context.Context, inc *domain.Incident) error {
	if inc.ID == "" {
		inc.ID = uuid.New().String()
	}
	_, err := r.db.NewInsert().Model(inc).Exec(ctx)
	return err
}

func (r *Repository) GetIncident(ctx context.Context, id string) (*domain.Incident, error) {
	inc := new(domain.Incident)
	if err := r.db.NewSelect().Model(inc).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return inc, nil
}

func (r *Repository) ListIncidents(ctx context.Context, clusterID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error) {
	var incidents []domain.Incident
	q := r.db.NewSelect().Model(&incidents).OrderExpr("created_at DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("list incidents: %w", err)
	}
	return incidents, nil
}

func (r *Repository) UpdateIncident(ctx context.Context, inc *domain.Incident) error {
	_, err := r.db.NewUpdate().Model(inc).WherePK().Exec(ctx)
	return err
}

func (r *Repository) GetMetrics(ctx context.Context, clusterID, namespace string) (*domain.IncidentMetrics, error) {
	m := &domain.IncidentMetrics{}
	type countRow struct {
		Status string `bun:"status"`
		Count  int    `bun:"count"`
	}
	var counts []countRow
	q := r.db.NewSelect().
		TableExpr("incidents.incidents").
		ColumnExpr("status, count(*) AS count").
		GroupExpr("status")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if err := q.Scan(ctx, &counts); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	for _, c := range counts {
		if c.Status != "resolved" {
			m.OpenCount += c.Count
		} else {
			m.TotalResolved += c.Count
		}
	}

	// Severity count
	type sevRow struct {
		Severity string `bun:"severity"`
		Count    int    `bun:"count"`
	}
	var sevs []sevRow
	sq := r.db.NewSelect().
		TableExpr("incidents.incidents").
		ColumnExpr("severity, count(*) AS count").
		Where("status != 'resolved'").
		GroupExpr("severity")
	if clusterID != "" {
		sq = sq.Where("cluster_id = ?", clusterID)
	}
	if err := sq.Scan(ctx, &sevs); err == nil {
		for _, s := range sevs {
			if s.Severity == "critical" {
				m.CriticalCount = s.Count
			}
		}
	}

	// Average MTTR for resolved incidents in last 30 days.
	type mttrRow struct {
		Avg float64 `bun:"avg"`
	}
	var mttr mttrRow
	mq := r.db.NewSelect().
		TableExpr("incidents.incidents").
		ColumnExpr("COALESCE(AVG(mttr_secs), 0) AS avg").
		Where("status = 'resolved'").
		Where("resolved_at > ?", time.Now().UTC().Add(-30*24*time.Hour))
	if clusterID != "" {
		mq = mq.Where("cluster_id = ?", clusterID)
	}
	if err := mq.Scan(ctx, &mttr); err == nil {
		m.AvgMTTRSecs = mttr.Avg
	}
	return m, nil
}

// ─── Incident Events ──────────────────────────────────────────────────────────

func (r *Repository) AppendEvent(ctx context.Context, ev *domain.IncidentEvent) error {
	if ev.ID == "" {
		ev.ID = uuid.New().String()
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(ev).Exec(ctx)
	return err
}

func (r *Repository) ListEvents(ctx context.Context, incidentID string) ([]domain.IncidentEvent, error) {
	var events []domain.IncidentEvent
	if err := r.db.NewSelect().Model(&events).
		Where("incident_id = ?", incidentID).
		OrderExpr("occurred_at ASC").
		Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return events, nil
}

// ─── Runbooks ─────────────────────────────────────────────────────────────────

func (r *Repository) SaveRunbook(ctx context.Context, rb *domain.Runbook) error {
	if rb.ID == "" {
		rb.ID = uuid.New().String()
	}
	if rb.CreatedAt.IsZero() {
		rb.CreatedAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(rb).Exec(ctx)
	return err
}

func (r *Repository) GetRunbook(ctx context.Context, id string) (*domain.Runbook, error) {
	rb := new(domain.Runbook)
	if err := r.db.NewSelect().Model(rb).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return rb, nil
}

func (r *Repository) ListRunbooks(ctx context.Context, clusterID string) ([]domain.Runbook, error) {
	var runbooks []domain.Runbook
	q := r.db.NewSelect().Model(&runbooks).OrderExpr("created_at DESC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return runbooks, nil
}

func (r *Repository) UpdateRunbook(ctx context.Context, rb *domain.Runbook) error {
	_, err := r.db.NewUpdate().Model(rb).WherePK().Exec(ctx)
	return err
}

func (r *Repository) DeleteRunbook(ctx context.Context, id string) error {
	_, err := r.db.NewDelete().TableExpr("incidents.runbooks").Where("id = ?", id).Exec(ctx)
	return err
}

// ─── RunbookExecution ─────────────────────────────────────────────────────────

func (r *Repository) SaveExecution(ctx context.Context, exec *domain.RunbookExecution) error {
	if exec.ID == "" {
		exec.ID = uuid.New().String()
	}
	if exec.StartedAt.IsZero() {
		exec.StartedAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(exec).Exec(ctx)
	return err
}

func (r *Repository) UpdateExecution(ctx context.Context, exec *domain.RunbookExecution) error {
	_, err := r.db.NewUpdate().Model(exec).WherePK().Exec(ctx)
	return err
}

func (r *Repository) GetExecution(ctx context.Context, id string) (*domain.RunbookExecution, error) {
	exec := new(domain.RunbookExecution)
	if err := r.db.NewSelect().Model(exec).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return exec, nil
}

func (r *Repository) ListExecutions(ctx context.Context, incidentID string) ([]domain.RunbookExecution, error) {
	var execs []domain.RunbookExecution
	q := r.db.NewSelect().Model(&execs).OrderExpr("started_at DESC")
	if incidentID != "" {
		q = q.Where("incident_id = ?", incidentID)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return execs, nil
}

// ─── PostIncidentReport ───────────────────────────────────────────────────────

func (r *Repository) SavePIR(ctx context.Context, pir *domain.PostIncidentReport) error {
	if pir.ID == "" {
		pir.ID = uuid.New().String()
	}
	if pir.GeneratedAt.IsZero() {
		pir.GeneratedAt = time.Now().UTC()
	}
	_, err := r.db.NewInsert().Model(pir).
		On("CONFLICT (incident_id) DO UPDATE").
		Set("summary = EXCLUDED.summary").
		Set("root_cause = EXCLUDED.root_cause").
		Set("impact = EXCLUDED.impact").
		Set("action_items = EXCLUDED.action_items").
		Set("generated_at = EXCLUDED.generated_at").
		Exec(ctx)
	return err
}

func (r *Repository) GetPIR(ctx context.Context, incidentID string) (*domain.PostIncidentReport, error) {
	pir := new(domain.PostIncidentReport)
	if err := r.db.NewSelect().Model(pir).Where("incident_id = ?", incidentID).Scan(ctx); err != nil {
		return nil, err
	}
	return pir, nil
}

// ─── App incidents ────────────────────────────────────────────────────────────

func (r *Repository) FindOpenAppIncident(ctx context.Context, appID string) (*domain.Incident, error) {
	inc := new(domain.Incident)
	err := r.db.NewSelect().Model(inc).
		Where("app_id = ?", appID).
		Where("status != ?", domain.StatusResolved).
		OrderExpr("created_at DESC").
		Limit(1).
		Scan(ctx)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return inc, nil
}

func (r *Repository) ListAppIncidents(ctx context.Context, appID, namespace string, status domain.IncidentStatus, limit int) ([]domain.Incident, error) {
	var incidents []domain.Incident
	q := r.db.NewSelect().Model(&incidents).Where("app_id = ?", appID).OrderExpr("created_at DESC").Limit(limit)
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("list app incidents: %w", err)
	}
	return incidents, nil
}

func (r *Repository) SaveAppChange(ctx context.Context, c *domain.AppChange) (bool, error) {
	res, err := r.db.NewInsert().Model(c).On("CONFLICT (event_id) DO NOTHING").Exec(ctx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (r *Repository) ListAppChanges(ctx context.Context, appID string, since, until time.Time) ([]domain.AppChange, error) {
	var changes []domain.AppChange
	if err := r.db.NewSelect().Model(&changes).
		Where("app_id = ?", appID).
		Where("occurred_at >= ?", since).
		Where("occurred_at <= ?", until).
		OrderExpr("occurred_at ASC").
		Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return changes, nil
}

// ─── Remediations ─────────────────────────────────────────────────────────────

func (r *Repository) SaveRemediation(ctx context.Context, rm *domain.Remediation) (bool, error) {
	res, err := r.db.NewInsert().Model(rm).On("CONFLICT (incident_id, kind) DO NOTHING").Exec(ctx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (r *Repository) UpdateRemediation(ctx context.Context, rm *domain.Remediation, from domain.RemediationStatus) (bool, error) {
	res, err := r.db.NewUpdate().Model(rm).WherePK().Where("status = ?", from).Exec(ctx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *Repository) GetRemediation(ctx context.Context, id string) (*domain.Remediation, error) {
	rm := new(domain.Remediation)
	if err := r.db.NewSelect().Model(rm).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return rm, nil
}

func (r *Repository) ListRemediations(ctx context.Context, incidentID string) ([]domain.Remediation, error) {
	var out []domain.Remediation
	if err := r.db.NewSelect().Model(&out).
		Where("incident_id = ?", incidentID).
		OrderExpr("rank ASC, proposed_at ASC").
		Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return out, nil
}

func (r *Repository) ListRemediationsByStatus(ctx context.Context, status domain.RemediationStatus) ([]domain.Remediation, error) {
	var out []domain.Remediation
	if err := r.db.NewSelect().Model(&out).
		Where("status = ?", status).
		OrderExpr("applied_at ASC").
		Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return out, nil
}

// CountAppIncidents counts the app incidents that started in [from, to).
func (r *Repository) CountAppIncidents(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) (*domain.AppIncidentCounts, error) {
	counts := new(domain.AppIncidentCounts)
	err := r.db.NewRaw(`
		SELECT count(*),
			count(*) FILTER (WHERE i.resolved_at IS NULL),
			count(*) FILTER (WHERE i.resolved_at IS NOT NULL AND fixed.incident_id IS NOT NULL),
			count(*) FILTER (WHERE i.resolved_at IS NOT NULL AND fixed.incident_id IS NULL),
			COALESCE(avg(EXTRACT(EPOCH FROM (i.resolved_at - i.created_at)) / 60) FILTER (WHERE i.resolved_at IS NOT NULL), 0)
		FROM incidents.incidents i
		LEFT JOIN (SELECT DISTINCT incident_id FROM incidents.remediations WHERE status = ?) fixed ON fixed.incident_id = i.id
		WHERE i.tenant_id = ? AND i.cloud_space_id = ? AND i.app_id <> '' AND i.created_at >= ? AND i.created_at < ?`,
		string(domain.RemediationSucceeded), tenantID, cloudSpaceID, from, to,
	).Scan(ctx, &counts.Total, &counts.Open, &counts.Fixed, &counts.Manual, &counts.MeanResolutionMinutes)
	if err != nil {
		return nil, err
	}
	return counts, nil
}
