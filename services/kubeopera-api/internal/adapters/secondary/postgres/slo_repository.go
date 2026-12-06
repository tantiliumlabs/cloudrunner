package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// SLORepository stores tenant SLOs, hourly samples and sent burn alerts.
type SLORepository struct {
	db *sql.DB
}

func NewSLORepository(db *sql.DB) *SLORepository {
	return &SLORepository{db: db}
}

const sloColumns = `id, tenant_id, cloud_space_id, app_id, app_name, kind, target, window_days,
	latency_threshold_ms, source, notify_email, enabled, created_by, created_at, updated_at`

func scanSLO(row interface{ Scan(...interface{}) error }) (*models.SLO, error) {
	var s models.SLO
	var kind, source string
	if err := row.Scan(&s.ID, &s.TenantID, &s.CloudSpaceID, &s.AppID, &s.AppName, &kind, &s.Target, &s.WindowDays,
		&s.LatencyThresholdMs, &source, &s.NotifyEmail, &s.Enabled, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	s.Kind, s.Source = models.SLOKind(kind), models.SLOSource(source)
	return &s, nil
}

func (r *SLORepository) CreateSLO(ctx context.Context, s *models.SLO) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO app_slos (`+sloColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		s.ID, s.TenantID, s.CloudSpaceID, s.AppID, s.AppName, string(s.Kind), s.Target, s.WindowDays,
		s.LatencyThresholdMs, string(s.Source), s.NotifyEmail, s.Enabled, s.CreatedBy, s.CreatedAt, s.UpdatedAt)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return ports.ErrSLOExists
	}
	return err
}

func (r *SLORepository) UpdateSLO(ctx context.Context, s *models.SLO) error {
	res, err := r.db.ExecContext(ctx, `UPDATE app_slos SET target = $3, window_days = $4, latency_threshold_ms = $5,
		source = $6, notify_email = $7, enabled = $8, updated_at = $9 WHERE id = $1 AND tenant_id = $2`,
		s.ID, s.TenantID, s.Target, s.WindowDays, s.LatencyThresholdMs, string(s.Source), s.NotifyEmail, s.Enabled, s.UpdatedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ports.ErrSLONotFound
	}
	return nil
}

func (r *SLORepository) DeleteSLO(ctx context.Context, tenantID, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM app_slos WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	return err
}

func (r *SLORepository) GetSLO(ctx context.Context, tenantID, id string) (*models.SLO, error) {
	s, err := scanSLO(r.db.QueryRowContext(ctx, `SELECT `+sloColumns+` FROM app_slos WHERE id = $1 AND tenant_id = $2`, id, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrSLONotFound
	}
	return s, err
}

func (r *SLORepository) list(ctx context.Context, where string, args ...interface{}) ([]models.SLO, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+sloColumns+` FROM app_slos WHERE `+where+` ORDER BY app_name, kind`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.SLO
	for rows.Next() {
		s, err := scanSLO(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (r *SLORepository) ListSLOs(ctx context.Context, tenantID, cloudSpaceID string) ([]models.SLO, error) {
	return r.list(ctx, `tenant_id = $1 AND cloud_space_id = $2`, tenantID, cloudSpaceID)
}

func (r *SLORepository) ListEnabledSLOs(ctx context.Context) ([]models.SLO, error) {
	return r.list(ctx, `enabled`)
}

func (r *SLORepository) RecordSLOSamples(ctx context.Context, samples []models.SLOSample) error {
	if len(samples) == 0 {
		return nil
	}
	const columns = 5
	var sb strings.Builder
	sb.WriteString(`INSERT INTO app_slo_samples (slo_id, hour, good, total, source) VALUES `)
	args := make([]interface{}, 0, len(samples)*columns)
	for i, s := range samples {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "($%d, $%d, $%d, $%d, $%d)", i*columns+1, i*columns+2, i*columns+3, i*columns+4, i*columns+5)
		args = append(args, s.SLOID, s.Hour.UTC(), s.Good, s.Total, string(s.Source))
	}
	sb.WriteString(" ON CONFLICT (slo_id, hour) DO NOTHING")
	_, err := r.db.ExecContext(ctx, sb.String(), args...)
	return err
}

func (r *SLORepository) SLOSamples(ctx context.Context, sloIDs []string, from, to time.Time) ([]models.SLOSample, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT slo_id, hour, good, total, source FROM app_slo_samples
		WHERE slo_id = ANY($1) AND hour >= $2 AND hour < $3 ORDER BY hour`, pq.Array(sloIDs), from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.SLOSample
	for rows.Next() {
		var s models.SLOSample
		var source string
		if err := rows.Scan(&s.SLOID, &s.Hour, &s.Good, &s.Total, &source); err != nil {
			return nil, err
		}
		s.Source = models.SLOSource(source)
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *SLORepository) SampledHours(ctx context.Context, sloID string, from, to time.Time) (map[int64]bool, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT hour FROM app_slo_samples WHERE slo_id = $1 AND hour >= $2 AND hour < $3`,
		sloID, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]bool{}
	for rows.Next() {
		var h time.Time
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h.Unix()] = true
	}
	return out, rows.Err()
}

func (r *SLORepository) PruneSLOSamples(ctx context.Context, before time.Time) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM app_slo_samples WHERE hour < $1`, before.UTC())
	return err
}

func (r *SLORepository) MarkDefaultsApplied(ctx context.Context, appID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO app_slo_defaults (app_id) VALUES ($1) ON CONFLICT DO NOTHING`, appID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *SLORepository) MarkSLOAlert(ctx context.Context, sloID, severity string, periodStart time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO slo_alerts_sent (slo_id, severity, period_start) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, sloID, severity, periodStart.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *SLORepository) UnmarkSLOAlert(ctx context.Context, sloID, severity string, periodStart time.Time) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM slo_alerts_sent WHERE slo_id = $1 AND severity = $2 AND period_start = $3`,
		sloID, severity, periodStart.UTC())
	return err
}
