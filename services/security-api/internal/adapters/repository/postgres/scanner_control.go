package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

// ScannerControlRepository keeps the single scanner_control row.
type ScannerControlRepository struct {
	db *bun.DB
}

func NewScannerControlRepository(db *bun.DB) *ScannerControlRepository {
	return &ScannerControlRepository{db: db}
}

var _ ports.ScannerControlRepository = (*ScannerControlRepository)(nil)

type scannerControlRow struct {
	bun.BaseModel `bun:"table:scanner_control"`

	ID              int16      `bun:"id,pk"`
	ScheduleEnabled bool       `bun:"schedule_enabled"`
	Days            []int16    `bun:"days,array"`
	StartTime       string     `bun:"start_time"`
	DurationMinutes int        `bun:"duration_minutes"`
	Timezone        string     `bun:"timezone"`
	OverrideMode    *string    `bun:"override_mode"`
	OverrideUntil   *time.Time `bun:"override_until"`
	OverrideBy      *string    `bun:"override_by"`
	UpdatedAt       time.Time  `bun:"updated_at"`
	UpdatedBy       string     `bun:"updated_by"`
}

func (r *ScannerControlRepository) GetScannerControl(ctx context.Context) (*domain.ScannerControl, error) {
	row := new(scannerControlRow)
	err := r.db.NewSelect().Model(row).Where("id = 1").Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return &domain.ScannerControl{Schedule: domain.DefaultScannerSchedule()}, nil
	}
	if err != nil {
		return nil, err
	}
	return rowToControl(row), nil
}

func (r *ScannerControlRepository) SaveScannerControl(ctx context.Context, c *domain.ScannerControl) error {
	row := controlToRow(c)
	_, err := r.db.NewInsert().Model(row).
		On("CONFLICT (id) DO UPDATE").
		Set("schedule_enabled = EXCLUDED.schedule_enabled").
		Set("days = EXCLUDED.days").
		Set("start_time = EXCLUDED.start_time").
		Set("duration_minutes = EXCLUDED.duration_minutes").
		Set("timezone = EXCLUDED.timezone").
		Set("override_mode = EXCLUDED.override_mode").
		Set("override_until = EXCLUDED.override_until").
		Set("override_by = EXCLUDED.override_by").
		Set("updated_at = EXCLUDED.updated_at").
		Set("updated_by = EXCLUDED.updated_by").
		Exec(ctx)
	return err
}

func rowToControl(row *scannerControlRow) *domain.ScannerControl {
	days := make([]time.Weekday, 0, len(row.Days))
	for _, d := range row.Days {
		days = append(days, time.Weekday(d))
	}
	c := &domain.ScannerControl{
		Schedule: domain.ScannerSchedule{
			Enabled:         row.ScheduleEnabled,
			Days:            days,
			StartTime:       row.StartTime,
			DurationMinutes: row.DurationMinutes,
			Timezone:        row.Timezone,
		},
		UpdatedAt: row.UpdatedAt,
		UpdatedBy: row.UpdatedBy,
	}
	if row.OverrideMode != nil && row.OverrideUntil != nil {
		o := &domain.ScannerOverride{Mode: *row.OverrideMode, Until: *row.OverrideUntil}
		if row.OverrideBy != nil {
			o.By = *row.OverrideBy
		}
		c.Override = o
	}
	return c
}

func controlToRow(c *domain.ScannerControl) *scannerControlRow {
	days := make([]int16, 0, len(c.Schedule.Days))
	for _, d := range c.Schedule.Days {
		days = append(days, int16(d))
	}
	row := &scannerControlRow{
		ID:              1,
		ScheduleEnabled: c.Schedule.Enabled,
		Days:            days,
		StartTime:       c.Schedule.StartTime,
		DurationMinutes: c.Schedule.DurationMinutes,
		Timezone:        c.Schedule.Timezone,
		UpdatedAt:       c.UpdatedAt,
		UpdatedBy:       c.UpdatedBy,
	}
	if c.Override != nil {
		mode, until, by := c.Override.Mode, c.Override.Until, c.Override.By
		row.OverrideMode, row.OverrideUntil, row.OverrideBy = &mode, &until, &by
	}
	return row
}
