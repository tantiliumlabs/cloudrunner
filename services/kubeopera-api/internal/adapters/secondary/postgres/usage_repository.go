package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type UsageRepository struct {
	db *sql.DB
}

func NewUsageRepository(db *sql.DB) *UsageRepository {
	return &UsageRepository{db: db}
}

func (r *UsageRepository) RecordUsage(ctx context.Context, samples []models.UsageSample) error {
	if len(samples) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString(`INSERT INTO app_usage_samples
		(cloud_space_id, tenant_id, host_namespace, app_id, app_name, period_start, period_secs, cpu_core_seconds, mem_gb_seconds, pods, disk_gb_seconds, disk_secs, cpu_used_core_seconds, mem_used_gb_seconds)
		VALUES `)
	const columns = 14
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
		args = append(args, s.CloudSpaceID, s.TenantID, s.HostNamespace, s.AppID, s.AppName, s.PeriodStart.UTC(),
			s.PeriodSecs, s.CPUCoreSeconds, s.MemGBSeconds, s.Pods, s.DiskGBSeconds, s.DiskSecs,
			sql.NullFloat64{Float64: s.CPUUsedCoreSeconds, Valid: s.UsageMeasured},
			sql.NullFloat64{Float64: s.MemUsedGBSeconds, Valid: s.UsageMeasured})
	}
	sb.WriteString(" ON CONFLICT (host_namespace, app_id, period_start) DO NOTHING")
	if _, err := r.db.ExecContext(ctx, sb.String(), args...); err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	return nil
}

func (r *UsageRepository) UsageByAppDay(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) ([]models.UsageTotal, models.UsageCoverage, error) {
	var cov models.UsageCoverage
	rows, err := r.db.QueryContext(ctx, `
		SELECT app_id, MAX(app_name), date_trunc('day', period_start AT TIME ZONE 'UTC'),
		       SUM(cpu_core_seconds), SUM(mem_gb_seconds), SUM(disk_gb_seconds), SUM(disk_secs),
		       app_id <> '' AND NOT EXISTS (SELECT 1 FROM apps a WHERE a.id = app_id)
		FROM app_usage_samples
		WHERE tenant_id = $1 AND cloud_space_id = $2 AND period_start >= $3 AND period_start < $4
		GROUP BY app_id, 3
		ORDER BY 3, app_id`, tenantID, cloudSpaceID, from.UTC(), to.UTC())
	if err != nil {
		return nil, cov, fmt.Errorf("usage by app and day: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []models.UsageTotal
	for rows.Next() {
		var t models.UsageTotal
		if err := rows.Scan(&t.AppID, &t.AppName, &t.Day, &t.CPUCoreSeconds, &t.MemGBSeconds, &t.DiskGBSeconds, &t.DiskSecs, &t.AppDeleted); err != nil {
			return nil, cov, err
		}
		t.Day = time.Date(t.Day.Year(), t.Day.Month(), t.Day.Day(), 0, 0, 0, 0, time.UTC)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, cov, err
	}

	var first, last sql.NullTime
	var windowSecs sql.NullInt64
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT period_start), MIN(period_start), MAX(period_start), MAX(period_secs)
		FROM app_usage_samples
		WHERE tenant_id = $1 AND cloud_space_id = $2 AND period_start >= $3 AND period_start < $4`,
		tenantID, cloudSpaceID, from.UTC(), to.UTC()).Scan(&cov.Windows, &first, &last, &windowSecs); err != nil {
		return nil, cov, fmt.Errorf("usage coverage: %w", err)
	}
	if first.Valid {
		f, l := first.Time.UTC(), last.Time.UTC()
		cov.First, cov.Last = &f, &l
	}
	cov.WindowSecs = int(windowSecs.Int64)
	return out, cov, nil
}

func (r *UsageRepository) Utilization(ctx context.Context, tenantID, cloudSpaceID, hostNamespace string, from, to time.Time, bucketSecs int) ([]models.UtilizationRow, error) {
	byApp := hostNamespace != ""
	rows, err := r.db.QueryContext(ctx, `
		SELECT to_timestamp(floor(extract(epoch FROM period_start) / $5) * $5) AS bucket,
		       CASE WHEN $6 THEN app_id ELSE host_namespace END AS key,
		       MAX(CASE WHEN $6 THEN app_name ELSE host_namespace END),
		       SUM(cpu_core_seconds), SUM(mem_gb_seconds),
		       COALESCE(SUM(cpu_used_core_seconds), 0), COALESCE(SUM(mem_used_gb_seconds), 0),
		       COUNT(DISTINCT period_start),
		       COUNT(DISTINCT period_start) FILTER (WHERE cpu_used_core_seconds IS NOT NULL),
		       MAX(period_secs)
		FROM app_usage_samples
		WHERE tenant_id = $1 AND cloud_space_id = $2 AND period_start >= $3 AND period_start < $4
		  AND ($7 = '' OR host_namespace = $7)
		GROUP BY 1, 2
		ORDER BY 1, 2`, tenantID, cloudSpaceID, from.UTC(), to.UTC(), bucketSecs, byApp, hostNamespace)
	if err != nil {
		return nil, fmt.Errorf("utilization: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []models.UtilizationRow
	for rows.Next() {
		var u models.UtilizationRow
		if err := rows.Scan(&u.Bucket, &u.Key, &u.Label, &u.CPUCoreSeconds, &u.MemGBSeconds,
			&u.CPUUsedCoreSeconds, &u.MemUsedGBSeconds, &u.Windows, &u.MeasuredWindows, &u.WindowSecs); err != nil {
			return nil, err
		}
		u.Bucket = u.Bucket.UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}
