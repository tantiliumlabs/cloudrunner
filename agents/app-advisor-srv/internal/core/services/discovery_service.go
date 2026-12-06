package services

import (
	"context"
	"log/slog"
	"time"

	appdom "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/ports"
)

// DiscoveryService runs the periodic K8s workload discovery loop.
// It discovers all workloads in the vCluster, classifies their domain,
// and upserts AppProfile entries — never overwriting user-edited profiles.
type DiscoveryService struct {
	discoverer ports.AppDiscoverer
	classifier ports.AIAdvisor
	profiles   ports.ProfileRepository
	interval   time.Duration
}

func NewDiscoveryService(
	discoverer ports.AppDiscoverer,
	classifier ports.AIAdvisor,
	profiles ports.ProfileRepository,
	interval time.Duration,
) *DiscoveryService {
	return &DiscoveryService{
		discoverer: discoverer,
		classifier: classifier,
		profiles:   profiles,
		interval:   interval,
	}
}

// RunOnce performs a single discovery cycle.
func (s *DiscoveryService) RunOnce(ctx context.Context) error {
	slog.Info("starting app discovery cycle")

	apps, err := s.discoverer.DiscoverApps(ctx)
	if err != nil {
		return err
	}

	slog.Info("discovered workloads", "count", len(apps))
	now := time.Now().UTC()

	for _, app := range apps {
		appID := app.Namespace + "/" + app.Name

		// Never overwrite a user-edited profile.
		existing, _ := s.profiles.GetProfile(ctx, appID)
		if existing != nil && existing.ClassifiedBy == "user" {
			slog.Debug("skipping user-edited profile", "app_id", appID)
			continue
		}

		// If heuristic confidence is too low, ask Claude.
		dt := app.ClassifiedDomain
		conf := app.ClassificationConf
		by := app.ClassifiedBy
		if conf < 0.8 && s.classifier != nil {
			claudeDomain, claudeConf, classErr := s.classifier.ClassifyDomain(ctx, app)
			if classErr == nil && claudeConf > conf {
				dt = claudeDomain
				conf = claudeConf
				by = "claude"
			}
		}

		profile := &appdom.AppProfile{
			AppID:              appID,
			AppName:            app.Name,
			Namespace:          app.Namespace,
			Kind:               app.Kind,
			DomainType:         dt,
			ClassifiedBy:       by,
			ClassificationConf: conf,
			CreatedAt:          now,
			UpdatedAt:          now,
		}

		// Preserve existing user-provided metadata so auto-discovery never clobbers it.
		if existing != nil {
			profile.BusinessDescription = existing.BusinessDescription
			profile.Priorities = existing.Priorities
			profile.SLATargetMs = existing.SLATargetMs
			profile.PeakTrafficPattern = existing.PeakTrafficPattern
			profile.CreatedAt = existing.CreatedAt
		}

		if upsertErr := s.profiles.UpsertProfile(ctx, profile); upsertErr != nil {
			slog.Warn("failed to upsert profile", "app_id", appID, "err", upsertErr)
		} else {
			slog.Info("profiled app", "app_id", appID, "domain", dt, "confidence", conf, "by", by)
		}
	}

	return nil
}

// Run loops forever, calling RunOnce every interval. Respects ctx cancellation.
func (s *DiscoveryService) Run(ctx context.Context) {
	if err := s.RunOnce(ctx); err != nil {
		slog.Warn("initial discovery failed", "err", err)
	}

	tick := time.NewTicker(s.interval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			slog.Info("discovery service stopped")
			return
		case <-tick.C:
			if err := s.RunOnce(ctx); err != nil {
				slog.Warn("discovery cycle failed", "err", err)
			}
		}
	}
}
