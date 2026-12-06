package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// UptimeRepository stores address checks.
type UptimeRepository struct {
	db *sql.DB
}

func NewUptimeRepository(db *sql.DB) *UptimeRepository {
	return &UptimeRepository{db: db}
}

func (r *UptimeRepository) RecordUptime(ctx context.Context, samples []models.UptimeSample) error {
	if len(samples) == 0 {
		return nil
	}
	const columns = 6
	var sb strings.Builder
	sb.WriteString(`INSERT INTO app_uptime_samples (app_id, minute, tenant_id, cloud_space_id, app_name, up) VALUES `)
	args := make([]interface{}, 0, len(samples)*columns)
	for i, s := range samples {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("(")
		for c := 1; c <= columns; c++ {
			if c > 1 {
				sb.WriteString(", ")
			}
			fmt.Fprintf(&sb, "$%d", i*columns+c)
		}
		sb.WriteString(")")
		args = append(args, s.AppID, s.Minute, s.TenantID, s.CloudSpaceID, s.AppName, s.Up)
	}
	sb.WriteString(" ON CONFLICT (app_id, minute) DO NOTHING")
	_, err := r.db.ExecContext(ctx, sb.String(), args...)
	return err
}

func (r *UptimeRepository) UptimeByAppDay(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) ([]models.UptimeTotal, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT date_trunc('day', minute AT TIME ZONE 'UTC'), app_id, max(app_name),
			count(*), count(*) FILTER (WHERE up)
		FROM app_uptime_samples
		WHERE tenant_id = $1 AND cloud_space_id = $2 AND minute >= $3 AND minute < $4
		GROUP BY 1, 2`, tenantID, cloudSpaceID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.UptimeTotal
	for rows.Next() {
		var t models.UptimeTotal
		if err := rows.Scan(&t.Day, &t.AppID, &t.AppName, &t.Checks, &t.UpChecks); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *UptimeRepository) HasBeenUp(ctx context.Context, appID string) (bool, error) {
	var up bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_uptime_samples WHERE app_id = $1 AND up)`, appID).Scan(&up)
	return up, err
}

func (r *UptimeRepository) PruneUptime(ctx context.Context, before time.Time) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM app_uptime_samples WHERE minute < $1`, before)
	return err
}

// UptimeCounts counts one app's checks in [from, to).
func (r *UptimeRepository) UptimeCounts(ctx context.Context, appID string, from, to time.Time) (int, int, error) {
	var checks, up int
	err := r.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE up) FROM app_uptime_samples
		WHERE app_id = $1 AND minute >= $2 AND minute < $3`, appID, from.UTC(), to.UTC()).Scan(&checks, &up)
	return checks, up, err
}
