package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

type dbNodeAction struct {
	bun.BaseModel `bun:"table:nodes.node_actions"`

	ID        string    `bun:"id,pk"`
	ClusterID string    `bun:"cluster_id"`
	Target    string    `bun:"target"`
	Action    string    `bun:"action"`
	Actor     string    `bun:"actor"`
	Reason    string    `bun:"reason"`
	Force     bool      `bun:"force"`
	Before    string    `bun:"before"`
	After     string    `bun:"after"`
	Result    string    `bun:"result"`
	CreatedAt time.Time `bun:"created_at"`
}

// NodeActionRepository implements port.ActionLog. ready reports whether
// the database is up; while it isn't, writes are skipped (the action is
// still in the service log).
type NodeActionRepository struct {
	db    *bun.DB
	ready func() bool
}

func NewNodeActionRepository(db *bun.DB, ready func() bool) *NodeActionRepository {
	return &NodeActionRepository{db: db, ready: ready}
}

func (r *NodeActionRepository) Record(ctx context.Context, a *entity.NodeAction) error {
	if r.ready != nil && !r.ready() {
		return errDBUnavailable
	}
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	row := &dbNodeAction{
		ID: a.ID, ClusterID: a.Cluster, Target: a.Target, Action: a.Action, Actor: a.Actor, Reason: a.Reason,
		Force: a.Force, Before: a.Before, After: a.After, Result: a.Result, CreatedAt: a.CreatedAt,
	}
	_, err := r.db.NewInsert().Model(row).Exec(ctx)
	return err
}

func (r *NodeActionRepository) Recent(ctx context.Context, cluster, target string, limit int) ([]entity.NodeAction, error) {
	if r.ready != nil && !r.ready() {
		return nil, errDBUnavailable
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows []dbNodeAction
	q := r.db.NewSelect().Model(&rows).Where("cluster_id = ?", cluster).OrderExpr("created_at DESC").Limit(limit)
	if target != "" {
		q = q.Where("target = ?", target)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	out := make([]entity.NodeAction, 0, len(rows))
	for _, x := range rows {
		out = append(out, entity.NodeAction{
			ID: x.ID, Cluster: x.ClusterID, Target: x.Target, Action: x.Action, Actor: x.Actor, Reason: x.Reason,
			Force: x.Force, Before: x.Before, After: x.After, Result: x.Result, CreatedAt: x.CreatedAt,
		})
	}
	return out, nil
}
