package postgres

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

type PostureRepository struct {
	db *bun.DB
}

type reportRow struct {
	bun.BaseModel `bun:"table:security_posture_reports"`

	// id is VARCHAR(255) with no DB-side default (migration 00002) -- the
	// previous `type:uuid, default:gen_random_uuid()` tags didn't match the
	// actual column and nothing set this field before insert, so id was
	// always NULL against a NOT NULL PRIMARY KEY column (KUB-103, caught by
	// a real-Postgres test, not just a schema read). Generated explicitly
	// below instead of relying on either a Postgres extension or a
	// nonexistent column default.
	ID        string          `bun:"id,pk"`
	ClusterID string          `bun:"cluster_id"`
	Timestamp time.Time       `bun:"timestamp"`
	Payload   json.RawMessage `bun:"payload,type:jsonb"`
}

func unmarshalReportPayload(raw []byte, into *domain.SecurityPostureReport) error {
	// Preferred format: JSON object representing SecurityPostureReport.
	if err := json.Unmarshal(raw, into); err == nil {
		return nil
	}

	// Backward compatibility: older rows may have stored payload as a JSON string
	// containing base64(report-json). This happens if a []byte gets JSON-marshaled.
	var encoded string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return err
	}

	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	return json.Unmarshal(decoded, into)
}

func NewPostureRepository(db *bun.DB) ports.SecurityRepository {
	return &PostureRepository{db: db}
}

func (r *PostureRepository) UpsertReport(ctx context.Context, report *domain.SecurityPostureReport) error {
	if report == nil {
		return fmt.Errorf("report is nil")
	}
	if report.ClusterID == "" {
		return fmt.Errorf("cluster_id is required")
	}
	if report.Timestamp.IsZero() {
		report.Timestamp = time.Now().UTC()
	}

	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}

	id := report.ID
	if id == "" {
		id = uuid.NewString()
	}
	row := &reportRow{
		ID:        id,
		ClusterID: report.ClusterID,
		Timestamp: report.Timestamp,
		Payload:   payload,
	}

	// ON CONFLICT (cluster_id, timestamp) requires the unique constraint added
	// by migration 00003 -- 00002 only ever created a plain index, so this
	// upsert failed outright on every call until that constraint existed
	// (KUB-103). There's also no updated_at column on this table; the old
	// Set() referencing one failed independently of the constraint issue.
	_, err = r.db.NewInsert().Model(row).
		On("CONFLICT (cluster_id, timestamp) DO UPDATE").
		Set("payload = EXCLUDED.payload").
		Exec(ctx)

	return err
}

func (r *PostureRepository) GetLatestReport(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	row := new(reportRow)
	err := r.db.NewSelect().Model(row).
		Where("cluster_id = ?", clusterID).
		OrderExpr("timestamp DESC").
		Limit(1).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		// No scan has ever run for this cluster yet -- not a server error,
		// just an empty result. Callers (GetSummary et al.) build a valid
		// dashboard around a zero-value report rather than surfacing a 500
		// for what is really "no data yet".
		return &domain.SecurityPostureReport{ClusterID: clusterID}, nil
	}
	if err != nil {
		return nil, err
	}

	var report domain.SecurityPostureReport
	if err := unmarshalReportPayload(row.Payload, &report); err != nil {
		return nil, err
	}

	if report.ID == "" {
		report.ID = row.ID
	}
	if report.ClusterID == "" {
		report.ClusterID = row.ClusterID
	}
	if report.Timestamp.IsZero() {
		report.Timestamp = row.Timestamp
	}
	return &report, nil
}

func (r *PostureRepository) GetHistoricalReports(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.SecurityPostureReport, error) {
	rows := make([]reportRow, 0)
	query := r.db.NewSelect().Model(&rows).
		Where("cluster_id = ?", clusterID).
		Where("timestamp >= ?", start).
		Where("timestamp <= ?", end).
		OrderExpr("timestamp DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}

	if err := query.Scan(ctx); err != nil {
		return nil, err
	}

	reports := make([]*domain.SecurityPostureReport, 0, len(rows))
	for _, row := range rows {
		var report domain.SecurityPostureReport
		if err := unmarshalReportPayload(row.Payload, &report); err != nil {
			return nil, err
		}
		if report.ClusterID == "" {
			report.ClusterID = row.ClusterID
		}
		if report.Timestamp.IsZero() {
			report.Timestamp = row.Timestamp
		}
		reports = append(reports, &report)
	}

	return reports, nil
}

func (r *PostureRepository) GetTrendPoints(ctx context.Context, clusterID string, start, end time.Time) ([]domain.ScoreTrendPoint, error) {
	reports, err := r.GetHistoricalReports(ctx, clusterID, start, end, 0)
	if err != nil {
		return nil, err
	}

	points := make([]domain.ScoreTrendPoint, 0, len(reports))
	for _, report := range reports {
		points = append(points, domain.ScoreTrendPoint{
			Timestamp: report.Timestamp,
			Score:     report.OverallScore,
		})
	}
	return points, nil
}
