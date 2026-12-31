// Package postgres keeps the registry's catalogue.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/migrations"
)

// Store implements ports.Store.
type Store struct{ db *bun.DB }

// Open connects to dsn.
func Open(dsn string) *Store {
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	sqldb.SetMaxOpenConns(10)
	return &Store{db: bun.NewDB(sqldb, pgdialect.New())}
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Migrate applies the schema.
func (s *Store) Migrate(ctx context.Context) error {
	goose.SetBaseFS(migrations.FS)
	// Its own bookkeeping table, never shared with another service.
	goose.SetTableName("registry.goose_db_version")
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS registry`); err != nil {
		return err
	}
	return goose.UpContext(ctx, s.db.DB, ".")
}

type versionRow struct {
	bun.BaseModel `bun:"table:registry.agent_versions"`
	AgentID       string          `bun:"agent_id,pk"`
	Version       string          `bun:"version,pk"`
	Digest        string          `bun:"digest"`
	Definition    json.RawMessage `bun:"definition,type:jsonb"`
	Card          json.RawMessage `bun:"card,type:jsonb"`
	Endpoint      string          `bun:"endpoint"`
	Eval          json.RawMessage `bun:"eval,type:jsonb"`
	PublishedBy   string          `bun:"published_by"`
	PublishedAt   time.Time       `bun:"published_at"`
}

func (r versionRow) toDomain() (*domain.AgentVersion, error) {
	v := &domain.AgentVersion{Endpoint: r.Endpoint, PublishedBy: r.PublishedBy, PublishedAt: r.PublishedAt}
	if err := json.Unmarshal(r.Definition, &v.Definition); err != nil {
		return nil, fmt.Errorf("definition %s %s: %w", r.AgentID, r.Version, err)
	}
	if err := json.Unmarshal(r.Card, &v.Card); err != nil {
		return nil, fmt.Errorf("card %s %s: %w", r.AgentID, r.Version, err)
	}
	if err := json.Unmarshal(r.Eval, &v.Eval); err != nil {
		return nil, fmt.Errorf("eval %s %s: %w", r.AgentID, r.Version, err)
	}
	return v, nil
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

func (s *Store) AgentVersion(ctx context.Context, id, version string) (*domain.AgentVersion, error) {
	var r versionRow
	if err := s.db.NewSelect().Model(&r).Where("agent_id = ? AND version = ?", id, version).Scan(ctx); err != nil {
		return nil, notFound(err)
	}
	return r.toDomain()
}

func (s *Store) InsertAgentVersion(ctx context.Context, v domain.AgentVersion, current bool) error {
	def, err := json.Marshal(v.Definition)
	if err != nil {
		return err
	}
	card, err := json.Marshal(v.Card)
	if err != nil {
		return err
	}
	eval, err := json.Marshal(v.Eval)
	if err != nil {
		return err
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		row := &versionRow{AgentID: v.Definition.ID, Version: v.Definition.Version, Digest: v.Definition.Digest,
			Definition: def, Card: card, Endpoint: v.Endpoint, Eval: eval, PublishedBy: v.PublishedBy, PublishedAt: v.PublishedAt}
		if _, err := tx.NewInsert().Model(row).Exec(ctx); err != nil {
			return err
		}
		if !current {
			_, err := tx.ExecContext(ctx, `INSERT INTO registry.agents (id, current_version) VALUES (?, ?) ON CONFLICT (id) DO NOTHING`, row.AgentID, row.Version)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO registry.agents (id, current_version, updated_at) VALUES (?, ?, NOW())
			ON CONFLICT (id) DO UPDATE SET current_version = EXCLUDED.current_version, updated_at = NOW()`, row.AgentID, row.Version)
		return err
	})
}

func (s *Store) CurrentVersion(ctx context.Context, id string) (string, error) {
	var v string
	if err := s.db.NewSelect().Table("registry.agents").Column("current_version").Where("id = ?", id).Scan(ctx, &v); err != nil {
		return "", notFound(err)
	}
	return v, nil
}

func (s *Store) Agents(ctx context.Context) ([]domain.Agent, error) {
	return s.agents(ctx, "")
}

func (s *Store) Agent(ctx context.Context, id string) (*domain.Agent, error) {
	out, err := s.agents(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, domain.ErrNotFound
	}
	return &out[0], nil
}

func (s *Store) agents(ctx context.Context, id string) ([]domain.Agent, error) {
	var rows []versionRow
	q := s.db.NewSelect().Model(&rows).
		Join("JOIN registry.agents AS a ON a.id = version_row.agent_id AND a.current_version = version_row.version")
	if id != "" {
		q = q.Where("version_row.agent_id = ?", id)
	}
	if err := q.Order("version_row.agent_id").Scan(ctx); err != nil {
		return nil, err
	}
	var versions []struct {
		AgentID string `bun:"agent_id"`
		Version string `bun:"version"`
	}
	vq := s.db.NewSelect().Table("registry.agent_versions").Column("agent_id", "version")
	if id != "" {
		vq = vq.Where("agent_id = ?", id)
	}
	if err := vq.Scan(ctx, &versions); err != nil {
		return nil, err
	}
	byAgent := map[string][]string{}
	for _, v := range versions {
		byAgent[v.AgentID] = append(byAgent[v.AgentID], v.Version)
	}
	out := make([]domain.Agent, 0, len(rows))
	for _, r := range rows {
		v, err := r.toDomain()
		if err != nil {
			return nil, err
		}
		vs := byAgent[r.AgentID]
		sort.Slice(vs, func(i, j int) bool { return domain.NewerThan(vs[i], vs[j]) })
		out = append(out, domain.Agent{AgentVersion: *v, Versions: vs})
	}
	return out, nil
}

type entryRow struct {
	Key   string          `bun:"key"`
	Entry json.RawMessage `bun:"entry"`
}

func (s *Store) PutMCPServer(ctx context.Context, m domain.MCPServer) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO registry.mcp_servers (name, entry, published_by, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET entry = EXCLUDED.entry, published_by = EXCLUDED.published_by, updated_at = EXCLUDED.updated_at`,
		m.Name, string(raw), m.PublishedBy, m.UpdatedAt)
	return err
}

func (s *Store) MCPServers(ctx context.Context) ([]domain.MCPServer, error) {
	var rows []entryRow
	if err := s.db.NewRaw(`SELECT name AS key, entry FROM registry.mcp_servers ORDER BY name`).Scan(ctx, &rows); err != nil {
		return nil, err
	}
	out := make([]domain.MCPServer, 0, len(rows))
	for _, r := range rows {
		var m domain.MCPServer
		if err := json.Unmarshal(r.Entry, &m); err != nil {
			return nil, fmt.Errorf("mcp server %s: %w", r.Key, err)
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Store) MCPServer(ctx context.Context, name string) (*domain.MCPServer, error) {
	var raw json.RawMessage
	if err := s.db.NewRaw(`SELECT entry FROM registry.mcp_servers WHERE name = ?`, name).Scan(ctx, &raw); err != nil {
		return nil, notFound(err)
	}
	var m domain.MCPServer
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Store) PutModels(ctx context.Context, models []domain.ModelEntry) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, m := range models {
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO registry.models (ref, entry, published_by, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT (ref) DO UPDATE SET entry = EXCLUDED.entry, published_by = EXCLUDED.published_by, updated_at = EXCLUDED.updated_at`,
				m.Ref, string(raw), m.PublishedBy, m.UpdatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) Models(ctx context.Context) ([]domain.ModelEntry, error) {
	var rows []entryRow
	if err := s.db.NewRaw(`SELECT ref AS key, entry FROM registry.models ORDER BY ref`).Scan(ctx, &rows); err != nil {
		return nil, err
	}
	out := make([]domain.ModelEntry, 0, len(rows))
	for _, r := range rows {
		var m domain.ModelEntry
		if err := json.Unmarshal(r.Entry, &m); err != nil {
			return nil, fmt.Errorf("model %s: %w", r.Key, err)
		}
		out = append(out, m)
	}
	return out, nil
}
