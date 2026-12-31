package application

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// WithLimits adds the limits set on the Capacity page to the settings
// resources. If they can't be read nothing is returned, so the caller
// keeps its last settings: limits someone set never silently fall back to
// git's.
func WithLimits(s ports.SettingsSource, l ports.Limits) ports.SettingsSource {
	return limited{s, l}
}

type limited struct {
	ports.SettingsSource
	limits ports.Limits
}

func (l limited) Settings(ctx context.Context) (domain.Settings, error) {
	s, err := l.SettingsSource.Settings(ctx)
	if s.ReadAt.IsZero() {
		return s, err
	}
	ls, lerr := l.limits.Limits(ctx)
	if lerr != nil {
		return domain.Settings{}, fmt.Errorf("reading the page's limits: %w", lerr)
	}
	s.Limits = ls
	return s, err
}
