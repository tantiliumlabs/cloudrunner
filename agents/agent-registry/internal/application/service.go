// Package application is the registry's use cases.
package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/ports"
)

// Service publishes and reads the catalogue.
type Service struct {
	store ports.Store
	now   func() time.Time
}

func New(store ports.Store) *Service { return &Service{store: store, now: time.Now} }

// PublishResult says what a publish did.
type PublishResult struct {
	Created bool `json:"created"` // false: the same definition was already there
	Current bool `json:"current"` // this version is now the agent's current one
}

// PublishAgent records a version of an agent. Publishing the same
// definition again changes nothing; a different definition under a version
// already held is refused. A version becomes current when it is newer than
// the current one.
func (s *Service) PublishAgent(ctx context.Context, publisher string, d domain.Definition, endpoint string, eval domain.EvalSummary) (PublishResult, error) {
	if err := d.Validate(); err != nil {
		return PublishResult{}, err
	}
	if eval.Scenarios < 0 || eval.Passed < 0 || eval.Passed > eval.Scenarios {
		return PublishResult{}, fmt.Errorf("%w: eval counts", domain.ErrInvalid)
	}
	existing, err := s.store.AgentVersion(ctx, d.ID, d.Version)
	switch {
	case err == nil:
		if existing.Definition.Digest != d.Digest {
			return PublishResult{}, fmt.Errorf("%w: %s %s", domain.ErrVersionTaken, d.ID, d.Version)
		}
		cur, _ := s.store.CurrentVersion(ctx, d.ID)
		return PublishResult{Current: cur == d.Version}, nil
	case !errors.Is(err, domain.ErrNotFound):
		return PublishResult{}, err
	}
	current := true
	if cur, err := s.store.CurrentVersion(ctx, d.ID); err == nil {
		current = domain.NewerThan(d.Version, cur)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return PublishResult{}, err
	}
	if eval.Scenarios > 0 {
		eval.Score = float64(eval.Passed) / float64(eval.Scenarios)
	}
	v := domain.AgentVersion{
		Definition:  d,
		Card:        domain.BuildCard(d, endpoint),
		Endpoint:    endpoint,
		Eval:        eval,
		PublishedBy: publisher,
		PublishedAt: s.now().UTC(),
	}
	if err := s.store.InsertAgentVersion(ctx, v, current); err != nil {
		return PublishResult{}, err
	}
	return PublishResult{Created: true, Current: current}, nil
}

// PublishMCPServer replaces an MCP server's entry.
func (s *Service) PublishMCPServer(ctx context.Context, publisher string, m domain.MCPServer) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if prev, err := s.store.MCPServer(ctx, m.Name); err == nil && prev.PublishedBy != publisher {
		return fmt.Errorf("%w: %s is published by %s", domain.ErrInvalid, m.Name, prev.PublishedBy)
	}
	m.PublishedBy, m.UpdatedAt = publisher, s.now().UTC()
	return s.store.PutMCPServer(ctx, m)
}

// PublishModels records the models a publisher routes to.
func (s *Service) PublishModels(ctx context.Context, publisher string, models []domain.ModelEntry) error {
	for i := range models {
		if err := models[i].Validate(); err != nil {
			return err
		}
		models[i].PublishedBy, models[i].UpdatedAt = publisher, s.now().UTC()
	}
	return s.store.PutModels(ctx, models)
}

// Viewer is who is reading.
type Viewer struct {
	Staff bool // platform staff see everything
}

// Agents lists the agents the viewer may see: a tenant user sees only
// agents that work for tenants.
func (s *Service) Agents(ctx context.Context, v Viewer) ([]domain.Agent, error) {
	all, err := s.store.Agents(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, a := range all {
		if v.Staff || a.Definition.HasScope("tenant") {
			out = append(out, a)
		}
	}
	return out, nil
}

// Agent returns one agent, by ID or one of its earlier IDs.
func (s *Service) Agent(ctx context.Context, v Viewer, idOrAlias string) (*domain.Agent, error) {
	a, err := s.store.Agent(ctx, idOrAlias)
	if errors.Is(err, domain.ErrNotFound) {
		a, err = s.byAlias(ctx, idOrAlias)
	}
	if err != nil {
		return nil, err
	}
	if !v.Staff && !a.Definition.HasScope("tenant") {
		return nil, domain.ErrNotFound
	}
	return a, nil
}

func (s *Service) byAlias(ctx context.Context, alias string) (*domain.Agent, error) {
	all, err := s.store.Agents(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		for _, a := range all[i].Definition.Aliases {
			if a == alias {
				return &all[i], nil
			}
		}
	}
	return nil, domain.ErrNotFound
}

// AgentVersion returns one version of an agent.
func (s *Service) AgentVersion(ctx context.Context, v Viewer, id, version string) (*domain.AgentVersion, error) {
	a, err := s.Agent(ctx, v, id)
	if err != nil {
		return nil, err
	}
	return s.store.AgentVersion(ctx, a.Definition.ID, version)
}

func (s *Service) MCPServers(ctx context.Context) ([]domain.MCPServer, error) {
	return s.store.MCPServers(ctx)
}

func (s *Service) MCPServer(ctx context.Context, name string) (*domain.MCPServer, error) {
	return s.store.MCPServer(ctx, name)
}

func (s *Service) Models(ctx context.Context) ([]domain.ModelEntry, error) {
	return s.store.Models(ctx)
}
