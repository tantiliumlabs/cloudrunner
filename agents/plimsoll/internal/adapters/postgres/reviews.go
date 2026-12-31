package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

const reviewColumns = `id, cluster_id, pool, created_at, expires_at, nodes, pool_nodes, plan, run_id, agent, agent_error, person`

// SaveReview stores a new review and returns its id.
func (s *Store) SaveReview(ctx context.Context, r domain.Review) (int64, error) {
	plan, err := json.Marshal(r.Plan)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO plimsoll.reviews
		(cluster_id, pool, created_at, expires_at, nodes, pool_nodes, plan, agent_error)
		VALUES (?, ?, ?, ?, ?, ?, ?::jsonb, ?) RETURNING id`,
		r.Cluster, r.Pool, r.CreatedAt, r.ExpiresAt, r.Nodes, r.PoolNodes, string(plan), r.AgentError).Scan(&id)
	return id, err
}

func (s *Store) reviews(ctx context.Context, where string, args ...any) ([]domain.Review, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+reviewColumns+" FROM plimsoll.reviews "+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Review
	for rows.Next() {
		var r domain.Review
		var plan, agent, person []byte
		if err := rows.Scan(&r.ID, &r.Cluster, &r.Pool, &r.CreatedAt, &r.ExpiresAt, &r.Nodes, &r.PoolNodes, &plan,
			&r.RunID, &agent, &r.AgentError, &person); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(plan, &r.Plan); err != nil {
			return nil, err
		}
		for raw, to := range map[*[]byte]**domain.Opinion{&agent: &r.Agent, &person: &r.Person} {
			if len(*raw) > 0 {
				*to = &domain.Opinion{}
				if err := json.Unmarshal(*raw, *to); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Review is one review, or ErrNotFound.
func (s *Store) Review(ctx context.Context, id int64) (*domain.Review, error) {
	rs, err := s.reviews(ctx, "WHERE id = ?", id)
	if err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return nil, ports.ErrNotFound
	}
	return &rs[0], nil
}

// LatestReview is the pool's newest review, or nil.
func (s *Store) LatestReview(ctx context.Context, k domain.PoolKey) (*domain.Review, error) {
	rs, err := s.reviews(ctx, "WHERE cluster_id = ? AND pool = ? ORDER BY created_at DESC, id DESC LIMIT 1", k.Cluster, k.Pool)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

// UnansweredReviews are open and wait for the agent.
func (s *Store) UnansweredReviews(ctx context.Context, now time.Time) ([]domain.Review, error) {
	return s.reviews(ctx, "WHERE expires_at > ? AND agent IS NULL AND agent_error = '' ORDER BY id", now)
}

// Reviews are the newest, for one cluster or ("") all.
func (s *Store) Reviews(ctx context.Context, cluster string, limit int) ([]domain.Review, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.reviews(ctx, "WHERE (? = '' OR cluster_id = ?) ORDER BY created_at DESC, id DESC LIMIT ?", cluster, cluster, limit)
}

// SetReviewRun records the agent's run.
func (s *Store) SetReviewRun(ctx context.Context, id int64, run string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE plimsoll.reviews SET run_id = ? WHERE id = ?", run, id)
	return err
}

// SetReviewAgent records the agent's opinion, or why it gave none.
func (s *Store) SetReviewAgent(ctx context.Context, id int64, o *domain.Opinion, failure string) error {
	var op *string
	if o != nil {
		b, err := json.Marshal(o)
		if err != nil {
			return err
		}
		v := string(b)
		op = &v
	}
	_, err := s.db.ExecContext(ctx, "UPDATE plimsoll.reviews SET agent = ?::jsonb, agent_error = ? WHERE id = ?", op, failure, id)
	return err
}

// SetReviewPerson records a person's decision, which stands from now.
func (s *Store) SetReviewPerson(ctx context.Context, id int64, o domain.Opinion) (*domain.Review, error) {
	b, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, "UPDATE plimsoll.reviews SET person = ?::jsonb, expires_at = ? WHERE id = ? AND expires_at > ?",
		string(b), o.At.Add(domain.ReviewFor), id, o.At)
	if err != nil {
		return nil, err
	}
	r, err := s.Review(ctx, id)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, errors.Join(ports.ErrReviewClosed, err)
	}
	return r, nil
}

// Pauses are the pauses in force.
func (s *Store) Pauses(ctx context.Context) ([]domain.Pause, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT cluster_id, reason, paused_by, paused_at, staff FROM plimsoll.pauses ORDER BY cluster_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Pause
	for rows.Next() {
		var p domain.Pause
		if err := rows.Scan(&p.Cluster, &p.Reason, &p.By, &p.At, &p.Staff); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetPause starts a pause. One already there is kept as it is.
func (s *Store) SetPause(ctx context.Context, p domain.Pause) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plimsoll.pauses (cluster_id, reason, paused_by, paused_at, staff)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (cluster_id) DO UPDATE
		SET reason = excluded.reason, paused_by = excluded.paused_by, paused_at = excluded.paused_at, staff = TRUE
		WHERE excluded.staff AND NOT pauses.staff`, p.Cluster, p.Reason, p.By, p.At, p.Staff)
	return err
}

// EndPause ends a pause; without one it does nothing.
func (s *Store) EndPause(ctx context.Context, cluster string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM plimsoll.pauses WHERE cluster_id = ?", cluster)
	return err
}

// Decision is one decision, or ErrNotFound.
func (s *Store) Decision(ctx context.Context, id int64) (*domain.Decision, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+decisionColumns+" FROM plimsoll.decisions WHERE id = ?", id)
	if err != nil {
		return nil, err
	}
	ds, err := scanDecisions(rows)
	if err != nil {
		return nil, err
	}
	if len(ds) == 0 {
		return nil, ports.ErrNotFound
	}
	return &ds[0], nil
}

// SetExplainRun records the run that explains a decision.
func (s *Store) SetExplainRun(ctx context.Context, id int64, run string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE plimsoll.decisions SET explain_run = ? WHERE id = ?", run, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ports.ErrNotFound
	}
	return nil
}
