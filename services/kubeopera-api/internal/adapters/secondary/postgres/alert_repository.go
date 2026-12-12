package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// AlertRepository stores alert rules, channels, alerts and unsent messages.
type AlertRepository struct {
	db *sql.DB
}

func NewAlertRepository(db *sql.DB) *AlertRepository {
	return &AlertRepository{db: db}
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func alertFound(res sql.Result, err error) error {
	ok, err := changed(res, err)
	if err == nil && !ok {
		return ports.ErrAlertNotFound
	}
	return err
}

// ---- rules ------------------------------------------------------------------

const alertRuleColumns = `id, tenant_id, cloud_space_id, app_id, app_name, kind, threshold, window_minutes,
	severity, enabled, created_by, created_at, updated_at`

func scanAlertRule(row scanner) (*models.AlertRule, error) {
	var r models.AlertRule
	if err := row.Scan(&r.ID, &r.TenantID, &r.CloudSpaceID, &r.AppID, &r.AppName, &r.Kind, &r.Threshold, &r.WindowMinutes,
		&r.Severity, &r.Enabled, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

func insertAlertRule(ctx context.Context, db execer, r *models.AlertRule, onConflict string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO alert_rules (`+alertRuleColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`+onConflict,
		r.ID, r.TenantID, r.CloudSpaceID, r.AppID, r.AppName, string(r.Kind), r.Threshold, r.WindowMinutes,
		r.Severity, r.Enabled, r.CreatedBy, r.CreatedAt.UTC(), r.UpdatedAt.UTC())
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return ports.ErrAlertRuleExists
	}
	return err
}

func (r *AlertRepository) CreateAlertRule(ctx context.Context, rule *models.AlertRule) error {
	return insertAlertRule(ctx, r.db, rule, "")
}

func (r *AlertRepository) UpdateAlertRule(ctx context.Context, rule *models.AlertRule) error {
	return alertFound(r.db.ExecContext(ctx, `UPDATE alert_rules SET threshold = $3, window_minutes = $4, severity = $5,
		enabled = $6, updated_at = $7 WHERE id = $1 AND tenant_id = $2`,
		rule.ID, rule.TenantID, rule.Threshold, rule.WindowMinutes, rule.Severity, rule.Enabled, rule.UpdatedAt.UTC()))
}

func (r *AlertRepository) DeleteAlertRule(ctx context.Context, tenantID, id string) error {
	return alertFound(r.db.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = $1 AND tenant_id = $2`, id, tenantID))
}

func (r *AlertRepository) GetAlertRule(ctx context.Context, tenantID, id string) (*models.AlertRule, error) {
	rule, err := scanAlertRule(r.db.QueryRowContext(ctx, `SELECT `+alertRuleColumns+` FROM alert_rules
		WHERE id = $1 AND tenant_id = $2`, id, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrAlertNotFound
	}
	return rule, err
}

func (r *AlertRepository) listRules(ctx context.Context, where string, args ...interface{}) ([]models.AlertRule, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+alertRuleColumns+` FROM alert_rules WHERE `+where+` ORDER BY app_name, kind`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.AlertRule
	for rows.Next() {
		rule, err := scanAlertRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rule)
	}
	return out, rows.Err()
}

func (r *AlertRepository) ListAlertRules(ctx context.Context, tenantID, cloudSpaceID string) ([]models.AlertRule, error) {
	return r.listRules(ctx, `tenant_id = $1 AND cloud_space_id = $2`, tenantID, cloudSpaceID)
}

func (r *AlertRepository) ListAllAlertRules(ctx context.Context) ([]models.AlertRule, error) {
	return r.listRules(ctx, `true`)
}

func (r *AlertRepository) ApplyAlertDefaults(ctx context.Context, cloudSpaceID string, rules []models.AlertRule) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	first, err := changed(tx.ExecContext(ctx, `INSERT INTO alert_defaults (cloud_space_id) VALUES ($1) ON CONFLICT DO NOTHING`, cloudSpaceID))
	if err != nil || !first {
		return false, err
	}
	for i := range rules {
		if err := insertAlertRule(ctx, tx, &rules[i], ` ON CONFLICT DO NOTHING`); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// ---- channels -----------------------------------------------------------------

const alertChannelColumns = `id, tenant_id, cloud_space_id, kind, name, target, sealed, critical_only, enabled,
	last_sent_at, last_error, created_by, created_at`

func scanAlertChannel(row scanner) (*models.AlertChannel, error) {
	var c models.AlertChannel
	if err := row.Scan(&c.ID, &c.TenantID, &c.CloudSpaceID, &c.Kind, &c.Name, &c.Target, &c.Sealed, &c.CriticalOnly, &c.Enabled,
		&c.LastSentAt, &c.LastError, &c.CreatedBy, &c.CreatedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *AlertRepository) CreateAlertChannel(ctx context.Context, c *models.AlertChannel) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO alert_channels (id, tenant_id, cloud_space_id, kind, name, target, sealed,
		critical_only, enabled, created_by, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		c.ID, c.TenantID, c.CloudSpaceID, string(c.Kind), c.Name, c.Target, c.Sealed, c.CriticalOnly, c.Enabled, c.CreatedBy, c.CreatedAt.UTC())
	return err
}

func (r *AlertRepository) UpdateAlertChannel(ctx context.Context, c *models.AlertChannel) error {
	return alertFound(r.db.ExecContext(ctx, `UPDATE alert_channels SET name = $3, critical_only = $4, enabled = $5
		WHERE id = $1 AND tenant_id = $2`, c.ID, c.TenantID, c.Name, c.CriticalOnly, c.Enabled))
}

func (r *AlertRepository) DeleteAlertChannel(ctx context.Context, tenantID, id string) error {
	return alertFound(r.db.ExecContext(ctx, `DELETE FROM alert_channels WHERE id = $1 AND tenant_id = $2`, id, tenantID))
}

func (r *AlertRepository) GetAlertChannel(ctx context.Context, tenantID, id string) (*models.AlertChannel, error) {
	c, err := scanAlertChannel(r.db.QueryRowContext(ctx, `SELECT `+alertChannelColumns+` FROM alert_channels
		WHERE id = $1 AND tenant_id = $2`, id, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrAlertNotFound
	}
	return c, err
}

func (r *AlertRepository) ListAlertChannels(ctx context.Context, tenantID, cloudSpaceID string) ([]models.AlertChannel, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+alertChannelColumns+` FROM alert_channels
		WHERE tenant_id = $1 AND cloud_space_id = $2 ORDER BY created_at`, tenantID, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.AlertChannel
	for rows.Next() {
		c, err := scanAlertChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (r *AlertRepository) ClaimAlertChannelTest(ctx context.Context, id string, now, notSince time.Time) (bool, error) {
	return changed(r.db.ExecContext(ctx, `UPDATE alert_channels SET last_test_at = $2
		WHERE id = $1 AND (last_test_at IS NULL OR last_test_at < $3)`, id, now.UTC(), notSince.UTC()))
}

func (r *AlertRepository) RecordAlertChannelSend(ctx context.Context, id string, at time.Time, sendErr string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE alert_channels SET last_error = $2,
		last_sent_at = CASE WHEN $2 = '' THEN $3 ELSE last_sent_at END WHERE id = $1`, id, sendErr, at.UTC())
	return err
}

// ---- alerts -------------------------------------------------------------------

const alertEventColumns = `e.id, e.rule_id, e.tenant_id, e.cloud_space_id, e.app_id, e.app_name, e.kind, e.severity,
	e.threshold, e.value, e.window_minutes, e.summary, e.started_at, e.ok_since, e.resolved_at`

func alertEventFields(e *models.AlertEvent) []interface{} {
	return []interface{}{&e.ID, &e.RuleID, &e.TenantID, &e.CloudSpaceID, &e.AppID, &e.AppName, &e.Kind, &e.Severity,
		&e.Threshold, &e.Value, &e.WindowMinutes, &e.Summary, &e.StartedAt, &e.OKSince, &e.ResolvedAt}
}

func (r *AlertRepository) OpenAlert(ctx context.Context, e *models.AlertEvent) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	first, err := changed(tx.ExecContext(ctx, `INSERT INTO alert_events (id, rule_id, tenant_id, cloud_space_id, app_id, app_name,
		kind, severity, threshold, value, window_minutes, summary, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (rule_id, app_id) WHERE resolved_at IS NULL DO NOTHING`,
		e.ID, e.RuleID, e.TenantID, e.CloudSpaceID, e.AppID, e.AppName, string(e.Kind), e.Severity, e.Threshold, e.Value,
		e.WindowMinutes, e.Summary, e.StartedAt.UTC()))
	if err != nil || !first {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_deliveries (event_id, channel_id, type, created_at, next_at)
		SELECT $1, c.id, 'firing', $2, $2 FROM alert_channels c
		WHERE c.tenant_id = $3 AND c.cloud_space_id = $4 AND c.enabled AND (NOT c.critical_only OR $5 = 'critical')`,
		e.ID, e.StartedAt.UTC(), e.TenantID, e.CloudSpaceID, e.Severity); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (r *AlertRepository) SetAlertOKSince(ctx context.Context, id string, at *time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE alert_events SET ok_since = $2 WHERE id = $1 AND resolved_at IS NULL`, id, at)
	return err
}

func (r *AlertRepository) ResolveAlert(ctx context.Context, id string, at time.Time, notify bool) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	first, err := changed(tx.ExecContext(ctx, `UPDATE alert_events SET resolved_at = $2 WHERE id = $1 AND resolved_at IS NULL`, id, at.UTC()))
	if err != nil || !first {
		return false, err
	}
	if notify {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_deliveries (event_id, channel_id, type, created_at, next_at)
			SELECT d.event_id, d.channel_id, 'resolved', $2, $2 FROM alert_deliveries d
			JOIN alert_channels c ON c.id = d.channel_id AND c.enabled
			WHERE d.event_id = $1 AND d.type = 'firing'`, id, at.UTC()); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (r *AlertRepository) listEvents(ctx context.Context, rest string, args ...interface{}) ([]models.AlertEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+alertEventColumns+` FROM alert_events e `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.AlertEvent
	for rows.Next() {
		var e models.AlertEvent
		if err := rows.Scan(alertEventFields(&e)...); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *AlertRepository) ListOpenAlerts(ctx context.Context) ([]models.AlertEvent, error) {
	return r.listEvents(ctx, `WHERE e.resolved_at IS NULL`)
}

func (r *AlertRepository) ListAlerts(ctx context.Context, tenantID, cloudSpaceID string, limit int) ([]models.AlertEvent, error) {
	return r.listEvents(ctx, `WHERE e.tenant_id = $1 AND e.cloud_space_id = $2
		ORDER BY (e.resolved_at IS NULL) DESC, e.started_at DESC LIMIT $3`, tenantID, cloudSpaceID, limit)
}

func (r *AlertRepository) PruneAlerts(ctx context.Context, before time.Time) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM alert_events WHERE resolved_at < $1`, before.UTC())
	return err
}

// ---- messages -----------------------------------------------------------------

func (r *AlertRepository) ClaimAlertDeliveries(ctx context.Context, now, retryAt time.Time, limit int) ([]models.AlertDelivery, error) {
	rows, err := r.db.QueryContext(ctx, `WITH due AS (
			SELECT event_id, channel_id, type FROM alert_deliveries
			WHERE done_at IS NULL AND next_at <= $1 ORDER BY next_at LIMIT $3 FOR UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE alert_deliveries d SET attempts = d.attempts + 1, next_at = $2 FROM due
			WHERE d.event_id = due.event_id AND d.channel_id = due.channel_id AND d.type = due.type
			RETURNING d.event_id, d.channel_id, d.type, d.attempts, d.created_at
		)
		SELECT cl.type, cl.attempts, cl.created_at, `+alertEventColumns+`,
			c.id, c.tenant_id, c.cloud_space_id, c.kind, c.name, c.target, c.sealed, c.enabled
		FROM claimed cl JOIN alert_events e ON e.id = cl.event_id JOIN alert_channels c ON c.id = cl.channel_id
		ORDER BY cl.created_at`, now.UTC(), retryAt.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.AlertDelivery
	for rows.Next() {
		var d models.AlertDelivery
		c := &d.Channel
		dest := append([]interface{}{&d.Type, &d.Attempts, &d.CreatedAt}, alertEventFields(&d.Event)...)
		dest = append(dest, &c.ID, &c.TenantID, &c.CloudSpaceID, &c.Kind, &c.Name, &c.Target, &c.Sealed, &c.Enabled)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *AlertRepository) RetryAlertDelivery(ctx context.Context, d *models.AlertDelivery, next, now time.Time) error {
	var done *time.Time
	if next.IsZero() {
		at := now.UTC()
		done, next = &at, now
	}
	_, err := r.db.ExecContext(ctx, `UPDATE alert_deliveries SET next_at = $4, done_at = $5
		WHERE event_id = $1 AND channel_id = $2 AND type = $3`, d.Event.ID, d.Channel.ID, d.Type, next.UTC(), done)
	return err
}
