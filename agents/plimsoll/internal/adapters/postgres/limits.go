package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

const limitColumns = "cluster_id, pool, max_nodes, max_nodes_per_hour, max_hourly_cost, min_nodes, node_hourly_cost, set_by, set_at, staff"

type scanner interface{ Scan(dest ...any) error }

func scanLimits(r scanner) (domain.Limits, error) {
	var l domain.Limits
	var maxNodes, perHour, minNodes sql.NullInt64
	var maxCost, nodeCost sql.NullFloat64
	err := r.Scan(&l.Cluster, &l.Pool, &maxNodes, &perHour, &maxCost, &minNodes, &nodeCost, &l.By, &l.At, &l.Staff)
	l.MaxNodes, l.MaxNodesPerHour, l.MinNodes = intPtr(maxNodes), intPtr(perHour), intPtr(minNodes)
	l.MaxHourlyCost, l.NodeHourlyCost = floatPtr(maxCost), floatPtr(nodeCost)
	return l, err
}

func intPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// Limits are every limit set on the page.
func (s *Store) Limits(ctx context.Context) ([]domain.Limits, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+limitColumns+" FROM plimsoll.limits ORDER BY cluster_id, pool")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []domain.Limits{}
	for rows.Next() {
		l, err := scanLimits(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetLimits replaces the cluster's or pool's page limits and records the
// change, in one transaction.
func (s *Store) SetLimits(ctx context.Context, l domain.Limits) (domain.Limits, error) {
	old := domain.Limits{Cluster: l.Cluster, Pool: l.Pool}
	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		row := tx.QueryRowContext(ctx, "SELECT "+limitColumns+" FROM plimsoll.limits WHERE cluster_id = ? AND pool = ? FOR UPDATE", l.Cluster, l.Pool)
		switch got, err := scanLimits(row); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			old = got
		}
		if l.Empty() {
			if _, err := tx.ExecContext(ctx, "DELETE FROM plimsoll.limits WHERE cluster_id = ? AND pool = ?", l.Cluster, l.Pool); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, "INSERT INTO plimsoll.limits ("+limitColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (cluster_id, pool) DO UPDATE SET
			max_nodes = EXCLUDED.max_nodes, max_nodes_per_hour = EXCLUDED.max_nodes_per_hour,
			max_hourly_cost = EXCLUDED.max_hourly_cost, min_nodes = EXCLUDED.min_nodes,
			node_hourly_cost = EXCLUDED.node_hourly_cost, set_by = EXCLUDED.set_by,
			set_at = EXCLUDED.set_at, staff = EXCLUDED.staff`,
			l.Cluster, l.Pool, l.MaxNodes, l.MaxNodesPerHour, l.MaxHourlyCost, l.MinNodes, l.NodeHourlyCost,
			l.By, l.At, l.Staff); err != nil {
			return err
		}
		ob, err := json.Marshal(old)
		if err != nil {
			return err
		}
		nb, err := json.Marshal(l)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO plimsoll.limit_changes (cluster_id, pool, changed_by, staff, changed_at, old, new)
			VALUES (?, ?, ?, ?, ?, ?::jsonb, ?::jsonb)`, l.Cluster, l.Pool, l.By, l.Staff, l.At, string(ob), string(nb))
		return err
	})
	return old, err
}

// LimitChanges are the cluster's changes, newest first.
func (s *Store) LimitChanges(ctx context.Context, cluster string, limit int) ([]domain.LimitChange, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, cluster_id, pool, changed_by, staff, changed_at, old, new
		FROM plimsoll.limit_changes WHERE cluster_id = ? ORDER BY changed_at DESC, id DESC LIMIT ?`, cluster, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []domain.LimitChange{}
	for rows.Next() {
		var c domain.LimitChange
		var ob, nb []byte
		if err := rows.Scan(&c.ID, &c.Cluster, &c.Pool, &c.By, &c.Staff, &c.At, &ob, &nb); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(ob, &c.Old); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(nb, &c.New); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
