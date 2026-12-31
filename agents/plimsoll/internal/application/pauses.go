package application

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// WithPauses adds people's pauses to the settings resources. If the pauses
// can't be read nothing is returned, so the caller keeps its last settings,
// and the check just before a change fails closed.
func WithPauses(s ports.SettingsSource, p ports.Pauses) ports.SettingsSource {
	return pausable{s, p}
}

type pausable struct {
	ports.SettingsSource
	pauses ports.Pauses
}

func (p pausable) Settings(ctx context.Context) (domain.Settings, error) {
	s, err := p.SettingsSource.Settings(ctx)
	if s.ReadAt.IsZero() {
		return s, err
	}
	ps, perr := p.pauses.Pauses(ctx)
	if perr != nil {
		return domain.Settings{}, fmt.Errorf("reading pauses: %w", perr)
	}
	s.Pauses = ps
	return s, err
}

func (p pausable) Paused(ctx context.Context, cluster string) (bool, error) {
	off, err := p.SettingsSource.Paused(ctx, cluster)
	if off || err != nil {
		return off, err
	}
	ps, err := p.pauses.Pauses(ctx)
	if err != nil {
		return false, fmt.Errorf("reading pauses: %w", err)
	}
	_, off = domain.Settings{Pauses: ps}.PausedFor(cluster)
	return off, nil
}
