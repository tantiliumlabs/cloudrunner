// Package memory is an in-memory ports.Store for tests.
package memory

import (
	"context"
	"sort"
	"sync"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
)

type Store struct {
	mu       sync.Mutex
	versions map[string]map[string]domain.AgentVersion
	current  map[string]string
	servers  map[string]domain.MCPServer
	models   map[string]domain.ModelEntry
}

func New() *Store {
	return &Store{versions: map[string]map[string]domain.AgentVersion{}, current: map[string]string{},
		servers: map[string]domain.MCPServer{}, models: map[string]domain.ModelEntry{}}
}

func (s *Store) AgentVersion(_ context.Context, id, version string) (*domain.AgentVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.versions[id][version]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &v, nil
}

func (s *Store) InsertAgentVersion(_ context.Context, v domain.AgentVersion, current bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := v.Definition.ID
	if s.versions[id] == nil {
		s.versions[id] = map[string]domain.AgentVersion{}
	}
	s.versions[id][v.Definition.Version] = v
	if _, ok := s.current[id]; current || !ok {
		s.current[id] = v.Definition.Version
	}
	return nil
}

func (s *Store) CurrentVersion(_ context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.current[id]
	if !ok {
		return "", domain.ErrNotFound
	}
	return v, nil
}

func (s *Store) Agents(ctx context.Context) ([]domain.Agent, error) {
	s.mu.Lock()
	ids := make([]string, 0, len(s.current))
	for id := range s.current {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	sort.Strings(ids)
	out := make([]domain.Agent, 0, len(ids))
	for _, id := range ids {
		a, err := s.Agent(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, nil
}

func (s *Store) Agent(_ context.Context, id string) (*domain.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.current[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	var vs []string
	for v := range s.versions[id] {
		vs = append(vs, v)
	}
	sort.Slice(vs, func(i, j int) bool { return domain.NewerThan(vs[i], vs[j]) })
	return &domain.Agent{AgentVersion: s.versions[id][cur], Versions: vs}, nil
}

func (s *Store) PutMCPServer(_ context.Context, m domain.MCPServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.servers[m.Name] = m
	return nil
}

func (s *Store) MCPServers(context.Context) ([]domain.MCPServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.MCPServer, 0, len(s.servers))
	for _, m := range s.servers {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Store) MCPServer(_ context.Context, name string) (*domain.MCPServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.servers[name]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &m, nil
}

func (s *Store) PutModels(_ context.Context, models []domain.ModelEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range models {
		s.models[m.Ref] = m
	}
	return nil
}

func (s *Store) Models(context.Context) ([]domain.ModelEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.ModelEntry, 0, len(s.models))
	for _, m := range s.models {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}

func (s *Store) Ping(context.Context) error { return nil }
