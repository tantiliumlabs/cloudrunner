package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

type dbNodeDrain struct {
	bun.BaseModel `bun:"table:nodes.node_drains"`

	ID         string                  `bun:"id,pk"`
	ClusterID  string                  `bun:"cluster_id"`
	Node       string                  `bun:"node"`
	Actor      string                  `bun:"actor"`
	Reason     string                  `bun:"reason"`
	Force      bool                    `bun:"force"`
	Surge      bool                    `bun:"surge"`
	Status     string                  `bun:"status"`
	Phase      string                  `bun:"phase"`
	Message    string                  `bun:"message"`
	Pods       []entity.DrainPodResult `bun:"pods,type:jsonb"`
	StartedAt  time.Time               `bun:"started_at"`
	FinishedAt *time.Time              `bun:"finished_at"`
}

func toDBDrain(d *entity.Drain) *dbNodeDrain {
	pods := d.Pods
	if pods == nil {
		pods = []entity.DrainPodResult{}
	}
	return &dbNodeDrain{
		ID: d.ID, ClusterID: d.Cluster, Node: d.Node, Actor: d.Actor, Reason: d.Reason, Force: d.Force, Surge: d.Surge,
		Status: d.Status, Phase: d.Phase, Message: d.Message, Pods: pods, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt,
	}
}

func (x *dbNodeDrain) entity() entity.Drain {
	return entity.Drain{
		ID: x.ID, Cluster: x.ClusterID, Node: x.Node, Actor: x.Actor, Reason: x.Reason, Force: x.Force, Surge: x.Surge,
		Status: x.Status, Phase: x.Phase, Message: x.Message, Pods: x.Pods, StartedAt: x.StartedAt, FinishedAt: x.FinishedAt,
	}
}

// NodeDrainRepository implements port.DrainStore. While the database is
// down, calls return errDBUnavailable and the drain service carries on
// from memory.
type NodeDrainRepository struct {
	db    *bun.DB
	ready func() bool
}

func NewNodeDrainRepository(db *bun.DB, ready func() bool) *NodeDrainRepository {
	return &NodeDrainRepository{db: db, ready: ready}
}

func (r *NodeDrainRepository) up() error {
	if r.ready != nil && !r.ready() {
		return errDBUnavailable
	}
	return nil
}

// Save inserts or replaces a drain.
func (r *NodeDrainRepository) Save(ctx context.Context, d *entity.Drain) error {
	if err := r.up(); err != nil {
		return err
	}
	_, err := r.db.NewInsert().Model(toDBDrain(d)).
		On("CONFLICT (id) DO UPDATE").
		Set("status = EXCLUDED.status, phase = EXCLUDED.phase, message = EXCLUDED.message, pods = EXCLUDED.pods, finished_at = EXCLUDED.finished_at").
		Exec(ctx)
	return err
}

// Get returns a drain, or (nil, nil) when there is none.
func (r *NodeDrainRepository) Get(ctx context.Context, id string) (*entity.Drain, error) {
	if err := r.up(); err != nil {
		return nil, err
	}
	var row dbNodeDrain
	err := r.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := row.entity()
	return &d, nil
}

// StartedSince returns drains started at or after since, newest first.
func (r *NodeDrainRepository) StartedSince(ctx context.Context, since time.Time) ([]entity.Drain, error) {
	if err := r.up(); err != nil {
		return nil, err
	}
	var rows []dbNodeDrain
	if err := r.db.NewSelect().Model(&rows).Where("started_at >= ?", since).OrderExpr("started_at DESC").Limit(500).Scan(ctx); err != nil {
		return nil, err
	}
	out := make([]entity.Drain, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].entity())
	}
	return out, nil
}

// MarkInterrupted closes every drain still marked running (cut off by a
// restart) and returns them as they now are.
func (r *NodeDrainRepository) MarkInterrupted(ctx context.Context, message string, at time.Time) ([]entity.Drain, error) {
	if err := r.up(); err != nil {
		return nil, err
	}
	var rows []dbNodeDrain
	_, err := r.db.NewUpdate().Model(&rows).
		Set("status = ?", entity.DrainInterrupted).Set("phase = 'done'").Set("message = ?", message).Set("finished_at = ?", at).
		Where("status = ?", entity.DrainRunning).
		Returning("*").
		Exec(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]entity.Drain, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].entity())
	}
	return out, nil
}
