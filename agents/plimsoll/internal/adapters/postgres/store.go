// Package postgres keeps Plimsoll's history, forecasts and decisions.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/migrations"
)

// Store implements ports.History.
type Store struct{ db *bun.DB }

// Open connects to dsn.
func Open(dsn string) *Store {
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	sqldb.SetMaxOpenConns(10)
	return &Store{db: bun.NewDB(sqldb, pgdialect.New())}
}

// Migrate applies the schema.
func (s *Store) Migrate(ctx context.Context) error {
	goose.SetBaseFS(migrations.FS)
	// Plimsoll's own bookkeeping table, so it never shares one with
	// another service in the same database.
	goose.SetTableName("plimsoll.goose_db_version")
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS plimsoll"); err != nil {
		return err
	}
	return goose.UpContext(ctx, s.db.DB, ".")
}

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// sampleFields maps the stored keys to a sample's values.
func sampleFields(s *domain.Sample) map[string]*float64 {
	return map[string]*float64{
		"dc": &s.DemandCPU, "dm": &s.DemandMemory, "dp": &s.DemandPods,
		"ac": &s.AllocatableCPU, "am": &s.AllocatableMemory,
		"sc": &s.SystemCPU, "sm": &s.SystemMemory,
		"hc": &s.HeadroomCPU, "hm": &s.HeadroomMemory, "n": &s.Nodes,
		"pc": &s.PendingCPU, "pm": &s.PendingMemory,
		"uc": &s.UsedCPU, "um": &s.UsedMemory,
	}
}

func stepIndex(at time.Time) (time.Time, int) {
	at = at.UTC().Truncate(domain.SampleStep)
	hour := at.Truncate(time.Hour)
	return hour, int(at.Sub(hour) / domain.SampleStep)
}

// SaveSample stores one step and fills in the actual demand on the
// forecasts made for it.
func (s *Store) SaveSample(ctx context.Context, k domain.PoolKey, sm domain.Sample) error {
	vals := map[string]float64{}
	for key, v := range sampleFields(&sm) {
		if !math.IsNaN(*v) && !math.IsInf(*v, 0) {
			vals[key] = *v
		}
	}
	hour, idx := stepIndex(sm.At)
	step, err := json.Marshal(map[string]any{strconv.Itoa(idx): vals})
	if err != nil {
		return err
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plimsoll.samples (cluster_id, pool, hour, steps) VALUES (?, ?, ?, ?::jsonb)
			ON CONFLICT (cluster_id, pool, hour) DO UPDATE SET steps = plimsoll.samples.steps || EXCLUDED.steps`,
			k.Cluster, k.Pool, hour, string(step)); err != nil {
			return err
		}
		at := sm.At.UTC().Truncate(domain.SampleStep)
		for _, r := range domain.Forecasted {
			v := sm.Demand(r)
			if math.IsNaN(v) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE plimsoll.forecasts SET actual = ?
				WHERE cluster_id = ? AND pool = ? AND resource = ? AND target = ?`,
				v, k.Cluster, k.Pool, string(r), at); err != nil {
				return err
			}
		}
		return nil
	})
}

// Samples returns every step in [since, until), missing ones as empty
// samples, oldest first.
func (s *Store) Samples(ctx context.Context, k domain.PoolKey, since, until time.Time) ([]domain.Sample, error) {
	since = since.UTC().Truncate(domain.SampleStep)
	until = until.UTC().Truncate(domain.SampleStep)
	if !until.After(since) {
		return nil, nil
	}
	n := int(until.Sub(since) / domain.SampleStep)
	out := make([]domain.Sample, n)
	for i := range out {
		out[i] = domain.EmptySample(since.Add(time.Duration(i) * domain.SampleStep))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT hour, steps FROM plimsoll.samples
		WHERE cluster_id = ? AND pool = ? AND hour >= ? AND hour < ? ORDER BY hour`,
		k.Cluster, k.Pool, since.Truncate(time.Hour), until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var hour time.Time
		var raw []byte
		if err := rows.Scan(&hour, &raw); err != nil {
			return nil, err
		}
		var steps map[string]map[string]float64
		if err := json.Unmarshal(raw, &steps); err != nil {
			return nil, fmt.Errorf("hour %s: %w", hour, err)
		}
		for key, vals := range steps {
			idx, err := strconv.Atoi(key)
			if err != nil {
				continue
			}
			at := hour.UTC().Add(time.Duration(idx) * domain.SampleStep)
			i := int(at.Sub(since) / domain.SampleStep)
			if at.Before(since) || i >= n {
				continue
			}
			fields := sampleFields(&out[i])
			for name, v := range vals {
				if p, ok := fields[name]; ok {
					*p = v
				}
			}
		}
	}
	return out, rows.Err()
}

// Pools are the pools seen in the last day.
func (s *Store) Pools(ctx context.Context) ([]domain.PoolKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT cluster_id, pool FROM plimsoll.samples
		WHERE hour > now() - interval '1 day' ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.PoolKey
	for rows.Next() {
		var k domain.PoolKey
		if err := rows.Scan(&k.Cluster, &k.Pool); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SaveForecast stores a forecast; a newer one for the same step replaces it.
func (s *Store) SaveForecast(ctx context.Context, f domain.ForecastRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plimsoll.forecasts (cluster_id, pool, resource, target, made_at, model, p50, p90, p99)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (cluster_id, pool, resource, target) DO UPDATE SET
			made_at = EXCLUDED.made_at, model = EXCLUDED.model,
			p50 = EXCLUDED.p50, p90 = EXCLUDED.p90, p99 = EXCLUDED.p99`,
		f.Cluster, f.Pool, string(f.Resource), f.Target.UTC().Truncate(domain.SampleStep), f.MadeAt,
		f.Model, f.P50, f.P90, f.P99)
	return err
}

// Forecasts made for steps from since on.
func (s *Store) Forecasts(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.ForecastRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT resource, target, made_at, model, p50, p90, p99, actual
		FROM plimsoll.forecasts WHERE cluster_id = ? AND pool = ? AND target >= ? ORDER BY target, resource`,
		k.Cluster, k.Pool, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ForecastRecord
	for rows.Next() {
		f := domain.ForecastRecord{PoolKey: k}
		var res string
		var actual sql.NullFloat64
		if err := rows.Scan(&res, &f.Target, &f.MadeAt, &f.Model, &f.P50, &f.P90, &f.P99, &actual); err != nil {
			return nil, err
		}
		f.Resource = domain.Resource(res)
		if actual.Valid {
			f.Actual = &actual.Float64
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Coverage is how often actual demand stayed at or under the p90.
func (s *Store) Coverage(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.Coverage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT resource,
			count(*) FILTER (WHERE actual <= p90), count(*)
		FROM plimsoll.forecasts
		WHERE cluster_id = ? AND pool = ? AND target >= ? AND actual IS NOT NULL
		GROUP BY resource ORDER BY resource`, k.Cluster, k.Pool, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Coverage
	for rows.Next() {
		var c domain.Coverage
		var res string
		if err := rows.Scan(&res, &c.Covered, &c.Total); err != nil {
			return nil, err
		}
		c.Resource = domain.Resource(res)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveDecision records a decision and returns its id.
func (s *Store) SaveDecision(ctx context.Context, d domain.Decision) (int64, error) {
	plan, err := json.Marshal(d.Plan)
	if err != nil {
		return 0, err
	}
	var change *string
	if d.Change != nil {
		b, err := json.Marshal(d.Change)
		if err != nil {
			return 0, err
		}
		c := string(b)
		change = &c
	}
	var price *string
	if d.Price != nil {
		b, err := json.Marshal(d.Price)
		if err != nil {
			return 0, err
		}
		p := string(b)
		price = &p
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO plimsoll.decisions
		(cluster_id, pool, made_at, mode, action, applied, verdict, plan, change, price)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?::jsonb, ?::jsonb, ?::jsonb) RETURNING id`,
		d.Plan.Cluster, d.Plan.Pool, d.Plan.At, string(d.Mode), string(d.Plan.Action), d.Applied, d.Verdict,
		string(plan), change, price).Scan(&id)
	return id, err
}

// PoolPrices are the last full prices seen, per pool.
func (s *Store) PoolPrices(ctx context.Context) (map[domain.PoolKey]domain.SeenPrice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cluster_id, pool, node_hourly_cost, source, seen_at FROM plimsoll.pool_prices`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[domain.PoolKey]domain.SeenPrice{}
	for rows.Next() {
		var k domain.PoolKey
		var p domain.SeenPrice
		if err := rows.Scan(&k.Cluster, &k.Pool, &p.NodeHourlyCost, &p.Source, &p.At); err != nil {
			return nil, err
		}
		out[k] = p
	}
	return out, rows.Err()
}

// SavePoolPrice replaces a pool's last price.
func (s *Store) SavePoolPrice(ctx context.Context, k domain.PoolKey, p domain.SeenPrice) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plimsoll.pool_prices (cluster_id, pool, node_hourly_cost, source, seen_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (cluster_id, pool) DO UPDATE
		SET node_hourly_cost = EXCLUDED.node_hourly_cost, source = EXCLUDED.source, seen_at = EXCLUDED.seen_at`,
		k.Cluster, k.Pool, p.NodeHourlyCost, p.Source, p.At)
	return err
}

// Decisions are the newest decisions, for one cluster or ("") all.
func (s *Store) Decisions(ctx context.Context, cluster string, limit int) ([]domain.Decision, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+decisionColumns+` FROM plimsoll.decisions
		WHERE (? = '' OR cluster_id = ?) ORDER BY made_at DESC, id DESC LIMIT ?`, cluster, cluster, limit)
	if err != nil {
		return nil, err
	}
	return scanDecisions(rows)
}

// Changes are the pool's decisions since then that asked for something.
func (s *Store) Changes(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.Decision, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+decisionColumns+` FROM plimsoll.decisions
		WHERE cluster_id = ? AND pool = ? AND made_at >= ? AND change IS NOT NULL ORDER BY made_at DESC, id DESC`,
		k.Cluster, k.Pool, since)
	if err != nil {
		return nil, err
	}
	return scanDecisions(rows)
}

const decisionColumns = "id, mode, applied, verdict, plan, change, explain_run, price"

func scanDecisions(rows *sql.Rows) ([]domain.Decision, error) {
	defer rows.Close()
	var out []domain.Decision
	for rows.Next() {
		var d domain.Decision
		var mode string
		var plan, change, price []byte
		if err := rows.Scan(&d.ID, &mode, &d.Applied, &d.Verdict, &plan, &change, &d.ExplainRun, &price); err != nil {
			return nil, err
		}
		d.Mode = domain.Mode(mode)
		if err := json.Unmarshal(plan, &d.Plan); err != nil {
			return nil, err
		}
		if len(change) > 0 {
			d.Change = &domain.Change{}
			if err := json.Unmarshal(change, d.Change); err != nil {
				return nil, err
			}
		}
		if len(price) > 0 {
			d.Price = &domain.PoolPrice{}
			if err := json.Unmarshal(price, d.Price); err != nil {
				return nil, err
			}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// NodesAddedSince sums the nodes applied decisions added to a pool.
func (s *Store) NodesAddedSince(ctx context.Context, k domain.PoolKey, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(GREATEST((change->>'nodes_added')::int, 0)), 0)
		FROM plimsoll.decisions WHERE cluster_id = ? AND pool = ? AND applied AND made_at >= ?`,
		k.Cluster, k.Pool, since).Scan(&n)
	return n, err
}

// Prune deletes everything older than before.
func (s *Store) Prune(ctx context.Context, before time.Time) error {
	var errs []error
	for _, q := range []string{
		`DELETE FROM plimsoll.samples WHERE hour < ?`,
		`DELETE FROM plimsoll.forecasts WHERE target < ?`,
		`DELETE FROM plimsoll.decisions WHERE made_at < ?`,
		`DELETE FROM plimsoll.reviews WHERE created_at < ?`,
	} {
		if _, err := s.db.ExecContext(ctx, q, before.Truncate(time.Hour)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
