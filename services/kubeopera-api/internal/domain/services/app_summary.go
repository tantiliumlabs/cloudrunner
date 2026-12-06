package services

import (
	"context"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// AppSummary is one row of the cloudspace home: an app's live state plus
// its most recent change, in a single call instead of one per app.
type AppSummary struct {
	ID      string              `json:"id"`
	Name    string              `json:"name"`
	Status  models.AppStatus    `json:"status"`
	Health  models.HealthStatus `json:"health"`
	Version string              `json:"version"`
	Image   string              `json:"image"`
	Domain  string              `json:"domain,omitempty"`
	// Kind is what the app runs as, so lists can tell background services
	// apart.
	Kind models.AppKind `json:"kind"`
	// Host is the address the app answers on: Domain when set, otherwise
	// its default <app>-<cloudspace>.apps.kubeopera.io. Empty for background
	// services, which have no public address.
	Host         string          `json:"host"`
	CloudSpaceID string          `json:"cloud_space_id,omitempty"`
	TenantCRName string          `json:"tenant_cr_name,omitempty"`
	Replicas     models.Replicas `json:"replicas"`
	UpdatedAt    time.Time       `json:"updated_at"`
	// LastDeploy is the newest DeployEvent, or nil for apps last changed
	// before deploy events were recorded -- the UI then falls back to
	// UpdatedAt and shows no author.
	LastDeploy *models.DeployEvent `json:"last_deploy"`
}

// AppSummaries lists apps (with the same filter and live status sync as
// ListApps) together with each app's latest deploy event.
func (s *AppService) AppSummaries(ctx context.Context, filter ports.AppFilter) ([]AppSummary, error) {
	if filter.PerPage <= 0 {
		filter.PerPage = 100
	}
	apps, _, err := s.ListApps(ctx, filter)
	if err != nil {
		return nil, err
	}
	latest := map[string]*models.DeployEvent{}
	if s.deployEvents != nil && len(apps) > 0 {
		ids := make([]string, len(apps))
		for i, a := range apps {
			ids[i] = a.ID
		}
		if latest, err = s.deployEvents.LatestByApp(ctx, filter.TenantID, ids); err != nil {
			return nil, fmt.Errorf("failed to load deploy events: %w", err)
		}
	}
	out := make([]AppSummary, 0, len(apps))
	for _, a := range apps {
		kind := a.EffectiveKind()
		host := ""
		if kind == models.AppKindWeb {
			host = a.Host()
		}
		out = append(out, AppSummary{
			ID: a.ID, Name: a.Name, Kind: kind, Status: a.Status, Health: a.Health, Version: a.Version, Image: a.Image,
			Domain: a.Configuration.Domain, Host: host, CloudSpaceID: a.CloudSpaceID, TenantCRName: a.TenantCRName,
			Replicas: a.Replicas, UpdatedAt: a.UpdatedAt, LastDeploy: latest[a.ID],
		})
	}
	return out, nil
}

// ListDeployEvents returns deploy events, newest first. When filter.AppID is
// set the app must be visible to filter.TenantID.
func (s *AppService) ListDeployEvents(ctx context.Context, filter ports.DeployEventFilter) ([]*models.DeployEvent, error) {
	if filter.AppID != "" {
		if _, err := s.GetApp(ctx, filter.AppID, filter.TenantID); err != nil {
			return nil, err
		}
	}
	if s.deployEvents == nil {
		return []*models.DeployEvent{}, nil
	}
	events, err := s.deployEvents.List(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("failed to list deploy events: %w", err)
	}
	return events, nil
}

// SummarizeDeployEvents counts the feed by type, for the same filter as
// ListDeployEvents (ignoring its change types and paging).
func (s *AppService) SummarizeDeployEvents(ctx context.Context, filter ports.DeployEventFilter) (models.DeploySummary, error) {
	if s.deployEvents == nil {
		return models.DeploySummary{ByType: map[models.ChangeType]int{}}, nil
	}
	summary, err := s.deployEvents.Summarize(ctx, filter)
	if err != nil {
		return summary, fmt.Errorf("failed to summarise deploy events: %w", err)
	}
	return summary, nil
}
