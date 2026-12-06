package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/domain"
)

type TelemetryRepository struct {
	db *bun.DB
}

func NewTelemetryRepository(db *bun.DB) *TelemetryRepository {
	return &TelemetryRepository{db: db}
}

func (r *TelemetryRepository) Save(ctx context.Context, snap *domain.TelemetrySnapshot) error {
	_, err := r.db.NewInsert().Model(snap).Exec(ctx)
	return err
}

func (r *TelemetryRepository) SaveEvent(ctx context.Context, event *domain.ClusterEvent) error {
	_, err := r.db.NewInsert().Model(event).Exec(ctx)
	return err
}

func (r *TelemetryRepository) Latest(ctx context.Context, clusterID string) (*domain.TelemetrySnapshot, error) {
	var snap domain.TelemetrySnapshot
	err := r.db.NewSelect().Model(&snap).
		Where("cluster_id = ?", clusterID).
		OrderExpr("timestamp DESC").
		Limit(1).
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest snapshot: %w", err)
	}
	return &snap, nil
}

func (r *TelemetryRepository) History(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.TelemetrySnapshot, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	var snaps []*domain.TelemetrySnapshot
	q := r.db.NewSelect().Model(&snaps).Where("cluster_id = ?", clusterID)
	if !start.IsZero() {
		q = q.Where("timestamp >= ?", start)
	}
	if !end.IsZero() {
		q = q.Where("timestamp <= ?", end)
	}
	err := q.OrderExpr("timestamp DESC").Limit(limit).Scan(ctx)
	return snaps, err
}

func (r *TelemetryRepository) RecentEvents(ctx context.Context, clusterID string, limit int) ([]*domain.ClusterEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var events []*domain.ClusterEvent
	err := r.db.NewSelect().Model(&events).
		Where("cluster_id = ?", clusterID).
		OrderExpr("last_seen DESC").
		Limit(limit).
		Scan(ctx)
	return events, err
}

func (r *TelemetryRepository) ClusterIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := r.db.NewSelect().
		TableExpr("observability.telemetry_snapshots").
		ColumnExpr("DISTINCT cluster_id").
		Scan(ctx, &ids)
	return ids, err
}
