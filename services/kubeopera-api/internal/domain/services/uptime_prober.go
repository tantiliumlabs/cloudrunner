package services

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const (
	uptimeInterval    = time.Minute
	uptimeConcurrency = 10
	uptimeRetention   = 400 * 24 * time.Hour
)

// UptimeProber checks every app that should be serving, once a minute, with
// the same test deploy-status uses. Samples are keyed by app and minute, so
// several replicas record one result.
type UptimeProber struct {
	apps   ports.AppRepository
	repo   ports.UptimeRepository
	probe  func(ctx context.Context, host string) bool
	domain func(app *models.App) string
	logger *zap.Logger
	now    func() time.Time
	// seenUp remembers apps that have answered, to save asking the database.
	seenUp map[string]bool
}

func NewUptimeProber(apps ports.AppRepository, repo ports.UptimeRepository, probe func(context.Context, string) bool, domain func(*models.App) string, logger *zap.Logger) *UptimeProber {
	return &UptimeProber{apps: apps, repo: repo, probe: probe, domain: domain, logger: logger, now: time.Now, seenUp: map[string]bool{}}
}

func (p *UptimeProber) Run(ctx context.Context) {
	tick := time.NewTicker(uptimeInterval)
	defer tick.Stop()
	var lastPrune time.Time
	for {
		p.ProbeOnce(ctx)
		if now := p.now(); now.Sub(lastPrune) > 24*time.Hour {
			lastPrune = now
			if err := p.repo.PruneUptime(ctx, now.Add(-uptimeRetention)); err != nil {
				p.logger.Error("uptime: prune failed", zap.Error(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// shouldBeServing is a web app that's meant to answer now. A stopped or
// still-creating app isn't down; one that's erroring or mid-rollout can be.
func shouldBeServing(app *models.App) bool {
	if app.EffectiveKind() != models.AppKindWeb || app.TenantID == "" || app.CloudSpaceID == "" {
		return false
	}
	switch app.Status {
	case models.AppStatusRunning, models.AppStatusError, models.AppStatusDeploying:
		return true
	}
	return false
}

// ProbeOnce checks every eligible app and records the results.
func (p *UptimeProber) ProbeOnce(ctx context.Context) {
	minute := p.now().UTC().Truncate(uptimeInterval)
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		samples []models.UptimeSample
		slots   = make(chan struct{}, uptimeConcurrency)
	)
	const perPage = 200
	for page := 1; ; page++ {
		apps, _, err := p.apps.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			p.logger.Error("uptime: couldn't list apps", zap.Error(err))
			break
		}
		for _, app := range apps {
			if !shouldBeServing(app) {
				continue
			}
			host := app.Configuration.Domain
			if host == "" {
				host = p.domain(app)
			}
			if host == "" {
				continue
			}
			wg.Add(1)
			slots <- struct{}{}
			go func(app *models.App, host string) {
				defer wg.Done()
				defer func() { <-slots }()
				up := p.probe(ctx, host)
				mu.Lock()
				defer mu.Unlock()
				samples = append(samples, models.UptimeSample{
					AppID: app.ID, TenantID: app.TenantID, CloudSpaceID: app.CloudSpaceID, AppName: app.Name, Minute: minute, Up: up,
				})
			}(app, host)
		}
		if len(apps) < perPage {
			break
		}
	}
	wg.Wait()
	// Shutting down mid-check would record healthy apps as down.
	if ctx.Err() != nil || len(samples) == 0 {
		return
	}
	samples = p.countedSamples(ctx, samples)
	if len(samples) == 0 {
		return
	}
	if err := p.repo.RecordUptime(ctx, samples); err != nil {
		p.logger.Error("uptime: couldn't record checks", zap.Error(err))
	}
}

// countedSamples drops failures from apps that have never answered. A new
// app's address takes minutes to get DNS and a certificate, and that isn't
// downtime. If the database can't say, the failure counts.
func (p *UptimeProber) countedSamples(ctx context.Context, samples []models.UptimeSample) []models.UptimeSample {
	counted := make([]models.UptimeSample, 0, len(samples))
	for _, s := range samples {
		if s.Up {
			p.seenUp[s.AppID] = true
		} else if !p.seenUp[s.AppID] {
			up, err := p.repo.HasBeenUp(ctx, s.AppID)
			if err == nil && !up {
				continue
			}
			if err == nil {
				p.seenUp[s.AppID] = true
			}
		}
		counted = append(counted, s)
	}
	return counted
}
