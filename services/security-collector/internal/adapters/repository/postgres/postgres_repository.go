package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"

	_ "github.com/lib/pq"
)

type PostgresRepository struct {
	db *sql.DB
}

func NewPostgresRepository(connectionString string) (*PostgresRepository, error) {
	db, err := sql.Open("postgres", connectionString)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	// Migrations now own schema creation. Do not create tables here.
	return &PostgresRepository{db: db}, nil
}

func (r *PostgresRepository) SavePostureReport(ctx context.Context, report *domain.SecurityPostureReport) error {
	reportJSON, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal report: %w", err)
	}

	query := `
		INSERT INTO security_posture_reports (id, cluster_id, timestamp, overall_score, report_data, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET
			overall_score = EXCLUDED.overall_score,
			report_data = EXCLUDED.report_data,
			updated_at = EXCLUDED.updated_at
	`

	_, err = r.db.ExecContext(ctx, query,
		report.ID,
		report.ClusterID,
		report.Timestamp,
		report.OverallScore,
		reportJSON,
		time.Now(),
	)

	if err != nil {
		return fmt.Errorf("failed to save posture report: %w", err)
	}

	return nil
}

func (r *PostgresRepository) GetLatestPostureReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	query := `
		SELECT id, cluster_id, timestamp, overall_score, report_data
		FROM security_posture_reports
		WHERE cluster_id = $1
		ORDER BY timestamp DESC
		LIMIT 1
	`

	var report domain.SecurityPostureReport
	var reportJSON []byte

	err := r.db.QueryRowContext(ctx, query, clusterID).Scan(
		&report.ID,
		&report.ClusterID,
		&report.Timestamp,
		&report.OverallScore,
		&reportJSON,
	)

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("no reports found for cluster: %s", clusterID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query latest report: %w", err)
	}

	if err := json.Unmarshal(reportJSON, &report); err != nil {
		return nil, fmt.Errorf("failed to unmarshal report: %w", err)
	}

	return &report, nil
}

func (r *PostgresRepository) GetPostureReportByID(ctx context.Context, reportID string) (*domain.SecurityPostureReport, error) {
	query := `
		SELECT id, cluster_id, timestamp, overall_score, report_data
		FROM security_posture_reports
		WHERE id = $1
	`

	var report domain.SecurityPostureReport
	var reportJSON []byte

	err := r.db.QueryRowContext(ctx, query, reportID).Scan(
		&report.ID,
		&report.ClusterID,
		&report.Timestamp,
		&report.OverallScore,
		&reportJSON,
	)

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("report not found: %s", reportID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query report: %w", err)
	}

	if err := json.Unmarshal(reportJSON, &report); err != nil {
		return nil, fmt.Errorf("failed to unmarshal report: %w", err)
	}

	return &report, nil
}

func (r *PostgresRepository) GetPostureReportsByCluster(ctx context.Context, clusterID string, limit int) ([]*domain.SecurityPostureReport, error) {
	query := `
		SELECT id, cluster_id, timestamp, overall_score, report_data
		FROM security_posture_reports
		WHERE cluster_id = $1
		ORDER BY timestamp DESC
		LIMIT $2
	`

	rows, err := r.db.QueryContext(ctx, query, clusterID, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query reports: %w", err)
	}
	defer rows.Close()

	return r.scanReports(rows)
}

func (r *PostgresRepository) GetPostureReportsByTimeRange(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]*domain.SecurityPostureReport, error) {
	query := `
		SELECT id, cluster_id, timestamp, overall_score, report_data
		FROM security_posture_reports
		WHERE cluster_id = $1 AND timestamp BETWEEN $2 AND $3
		ORDER BY timestamp DESC
	`

	rows, err := r.db.QueryContext(ctx, query, clusterID, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("failed to query reports by time range: %w", err)
	}
	defer rows.Close()

	return r.scanReports(rows)
}

func (r *PostgresRepository) GetPostureScoreTrend(ctx context.Context, clusterID string, startTime, endTime time.Time) ([]domain.ScoreTrendPoint, error) {
	query := `
		SELECT timestamp, overall_score
		FROM security_posture_reports
		WHERE cluster_id = $1 AND timestamp BETWEEN $2 AND $3
		ORDER BY timestamp ASC
	`

	rows, err := r.db.QueryContext(ctx, query, clusterID, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("failed to query trend points: %w", err)
	}
	defer rows.Close()

	points := make([]domain.ScoreTrendPoint, 0)
	for rows.Next() {
		var point domain.ScoreTrendPoint
		if err := rows.Scan(&point.Timestamp, &point.Score); err != nil {
			return nil, fmt.Errorf("failed to scan trend point: %w", err)
		}
		points = append(points, point)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("trend rows error: %w", err)
	}

	return points, nil
}

func (r *PostgresRepository) DeletePostureReport(ctx context.Context, reportID string) error {
	query := `DELETE FROM security_posture_reports WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, reportID)
	if err != nil {
		return fmt.Errorf("failed to delete report: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return fmt.Errorf("report not found: %s", reportID)
	}

	return nil
}

func (r *PostgresRepository) scanReports(rows *sql.Rows) ([]*domain.SecurityPostureReport, error) {
	var reports []*domain.SecurityPostureReport

	for rows.Next() {
		var report domain.SecurityPostureReport
		var reportJSON []byte

		if err := rows.Scan(
			&report.ID,
			&report.ClusterID,
			&report.Timestamp,
			&report.OverallScore,
			&reportJSON,
		); err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}

		if err := json.Unmarshal(reportJSON, &report); err != nil {
			return nil, fmt.Errorf("failed to unmarshal report: %w", err)
		}

		reports = append(reports, &report)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("row iteration error: %w", err)
	}

	return reports, nil
}

// DB exposes the underlying sql.DB for migrations and health checks.
func (r *PostgresRepository) DB() *sql.DB {
	return r.db
}

// Close closes the underlying DB connection.
func (r *PostgresRepository) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	return r.db.Close()
}
