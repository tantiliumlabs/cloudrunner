package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/uptrace/bun"
)

// Repository implements ports.AnomalyRepository using bun ORM.
type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

// ─── AnomalyEvent ─────────────────────────────────────────────────────────────

func (r *Repository) SaveEvent(ctx context.Context, event *domain.AnomalyEvent) error {
	if event.ID == "" {
		event.ID = uuid.New().String()
	}
	_, err := r.db.NewInsert().Model(event).Exec(ctx)
	return err
}

func (r *Repository) ListEvents(ctx context.Context, clusterID, namespace, severity string, start, end time.Time, limit int) ([]domain.AnomalyEvent, error) {
	var events []domain.AnomalyEvent
	q := r.db.NewSelect().Model(&events).OrderExpr("detected_at DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if namespace != "" {
		q = q.Where("namespace = ?", namespace)
	}
	if severity != "" {
		q = q.Where("severity = ?", severity)
	}
	if !start.IsZero() {
		q = q.Where("detected_at >= ?", start)
	}
	if !end.IsZero() {
		q = q.Where("detected_at <= ?", end)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("list events: %w", err)
	}
	return events, nil
}

func (r *Repository) GetEvent(ctx context.Context, id string) (*domain.AnomalyEvent, error) {
	event := new(domain.AnomalyEvent)
	if err := r.db.NewSelect().Model(event).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return event, nil
}

func (r *Repository) AcknowledgeEvent(ctx context.Context, id string) error {
	_, err := r.db.NewUpdate().
		TableExpr("anomaly.anomaly_events").
		Set("acknowledged = true").
		Where("id = ?", id).
		Exec(ctx)
	return err
}

func (r *Repository) GetStats(ctx context.Context, clusterID string) (*domain.AnomalyStats, error) {
	stats := &domain.AnomalyStats{ClusterID: clusterID}
	type row struct {
		Severity string `bun:"severity"`
		Count    int    `bun:"count"`
	}
	var rows []row
	q := r.db.NewSelect().
		TableExpr("anomaly.anomaly_events").
		ColumnExpr("severity, count(*) AS count").
		GroupExpr("severity")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx, &rows); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	for _, row := range rows {
		switch domain.Severity(row.Severity) {
		case domain.SeverityLow:
			stats.Low = row.Count
		case domain.SeverityMedium:
			stats.Medium = row.Count
		case domain.SeverityHigh:
			stats.High = row.Count
		case domain.SeverityCritical:
			stats.Critical = row.Count
		}
		stats.Total += row.Count
	}
	return stats, nil
}

// ─── AlertRule ────────────────────────────────────────────────────────────────

func (r *Repository) SaveAlertRule(ctx context.Context, rule *domain.AlertRule) error {
	if rule.ID == "" {
		rule.ID = uuid.New().String()
	}
	_, err := r.db.NewInsert().Model(rule).Exec(ctx)
	return err
}

func (r *Repository) ListAlertRules(ctx context.Context, clusterID string) ([]domain.AlertRule, error) {
	var rules []domain.AlertRule
	q := r.db.NewSelect().Model(&rules).OrderExpr("created_at DESC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return rules, nil
}

func (r *Repository) GetAlertRule(ctx context.Context, id string) (*domain.AlertRule, error) {
	rule := new(domain.AlertRule)
	if err := r.db.NewSelect().Model(rule).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return rule, nil
}

func (r *Repository) UpdateAlertRule(ctx context.Context, rule *domain.AlertRule) error {
	_, err := r.db.NewUpdate().Model(rule).WherePK().Exec(ctx)
	return err
}

func (r *Repository) DeleteAlertRule(ctx context.Context, id string) error {
	_, err := r.db.NewDelete().
		TableExpr("anomaly.alert_rules").
		Where("id = ?", id).
		Exec(ctx)
	return err
}

// ─── RemediationLog ───────────────────────────────────────────────────────────

func (r *Repository) SaveRemediation(ctx context.Context, log *domain.RemediationLog) error {
	if log.ID == "" {
		log.ID = uuid.New().String()
	}
	_, err := r.db.NewInsert().Model(log).Exec(ctx)
	return err
}

func (r *Repository) ListRemediations(ctx context.Context, clusterID string, limit int) ([]domain.RemediationLog, error) {
	var logs []domain.RemediationLog
	q := r.db.NewSelect().Model(&logs).OrderExpr("executed_at DESC").Limit(limit)
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if err := q.Scan(ctx); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return logs, nil
}

func (r *Repository) GetRemediation(ctx context.Context, id string) (*domain.RemediationLog, error) {
	log := new(domain.RemediationLog)
	if err := r.db.NewSelect().Model(log).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return log, nil
}

func (r *Repository) UpdateRemediation(ctx context.Context, log *domain.RemediationLog) error {
	_, err := r.db.NewUpdate().Model(log).WherePK().Exec(ctx)
	return err
}
