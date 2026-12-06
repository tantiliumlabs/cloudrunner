package services

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// ImageSourceFor returns the app that app may take its image from. The source
// must be in the same environment: keeping in step ships every new image of
// the source straight away, so a link across environments would put untested
// images into production. Links are one level deep, which also rules out
// loops.
func (s *AppService) ImageSourceFor(ctx context.Context, app *models.App, sourceID, tenantID string) (*models.App, error) {
	if sourceID == app.ID {
		return nil, pkgerrors.NewValidationError("a service can't take its image from itself")
	}
	source, err := s.appRepo.FindByID(ctx, sourceID, tenantID)
	if err != nil {
		return nil, pkgerrors.NewValidationError("the app to take the image from wasn't found")
	}
	if source.CloudSpaceID != app.CloudSpaceID ||
		(source.TenantCRName != "" && app.TenantCRName != "" && source.TenantCRName != app.TenantCRName) {
		return nil, pkgerrors.NewValidationError("the app to take the image from must be in the same environment")
	}
	if source.Workload != nil && source.Workload.SourceAppID != "" {
		return nil, pkgerrors.NewValidationError(source.Name + " takes its image from another app: choose that app instead")
	}
	if app.ID != "" {
		followers, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{TenantID: tenantID, SourceAppID: app.ID, PerPage: 1})
		if err != nil {
			return nil, err
		}
		if len(followers) > 0 {
			return nil, pkgerrors.NewValidationError(followers[0].Name + " takes its image from this service, so this one can't take its image from another app")
		}
	}
	return source, nil
}

// InheritImageSource carries a service's image link over to a workload being
// saved, unless that workload changes it: a client editing a schedule shouldn't
// have to resend the link, or lose it by leaving it out.
func InheritImageSource(previous, next *models.Workload) {
	if previous == nil || previous.SourceAppID == "" {
		return
	}
	if next.SourceAppID == "" {
		next.SourceAppID = previous.SourceAppID
	}
	if next.KeepInStep == nil && next.SourceAppID == previous.SourceAppID {
		next.KeepInStep = previous.KeepInStep
	}
}

// ApplyImageSource gives an existing service the workload next. Starting to
// follow an app moves the service to that app's image.
func (s *AppService) ApplyImageSource(ctx context.Context, app *models.App, next *models.Workload, tenantID string) error {
	wasFollowing := app.FollowsImage()
	previousSource := ""
	if app.Workload != nil {
		previousSource = app.Workload.SourceAppID
	}
	app.Workload = next
	if !app.FollowsImage() || (wasFollowing && next.SourceAppID == previousSource) {
		return nil
	}
	source, err := s.ImageSourceFor(ctx, app, next.SourceAppID, tenantID)
	if err != nil {
		return err
	}
	app.Image = source.Image
	app.Source = models.Source{Type: models.SourceTypeApp}
	return nil
}

// WatchImageSources keeps services in step with their source apps until ctx
// is cancelled.
func (s *AppService) WatchImageSources(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		s.SyncImageSources(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// SyncImageSources moves every service that keeps in step onto its source's
// current image. Comparing on a timer, rather than pushing when a source
// changes, means every way an image can change (CI, a rollback, an edit) is
// covered, and a service that was still being created, or whose update failed,
// catches up on a later pass.
func (s *AppService) SyncImageSources(ctx context.Context) {
	const perPage = 200
	for page := 1; ; page++ {
		apps, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{HasImageSource: true, Page: page, PerPage: perPage})
		if err != nil {
			s.logger.Warn("image sources: list services failed", zap.Error(err))
			return
		}
		for _, app := range apps {
			if err := s.syncImageSource(ctx, app); err != nil {
				s.logger.Warn("image sources: service not updated", zap.String("app", app.Name), zap.Error(err))
			}
		}
		if len(apps) < perPage {
			return
		}
	}
}

func (s *AppService) syncImageSource(ctx context.Context, listed *models.App) error {
	if !listed.FollowsImage() {
		return nil
	}
	source, err := s.appRepo.FindByID(ctx, listed.Workload.SourceAppID, listed.TenantID)
	if err != nil {
		return err
	}
	if source.Image == listed.Image {
		return nil
	}
	// The list leaves out some columns and may be behind the cluster.
	app, err := s.getAppSynced(ctx, listed.ID, listed.TenantID)
	if err != nil {
		return err
	}
	if app.Status == models.AppStatusCreating {
		return nil // the next pass catches it
	}
	previous := app.Image
	app.Image = source.Image
	deployCtx := models.WithDeployKind(ctx, models.DeployKindImage, map[string]any{"source_app_id": source.ID, "source_app": source.Name})
	if err := s.updateApp(deployCtx, app, listed.TenantID, true); err != nil {
		// The row is written before git. Left as it is, the row would say the
		// service is in step and no later pass would retry.
		app.Image = previous
		if restoreErr := s.appRepo.Update(ctx, app, listed.TenantID); restoreErr != nil {
			s.logger.Warn("image sources: restore after failed update", zap.String("app", app.Name), zap.Error(restoreErr))
		}
		return err
	}
	return nil
}

// unlinkImageSource runs when a source app is deleted: the services that
// followed it keep running their current image, and stop looking for updates.
func (s *AppService) unlinkImageSource(ctx context.Context, source *models.App) {
	const perPage = 200
	followers, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{TenantID: source.TenantID, SourceAppID: source.ID, PerPage: perPage})
	if err != nil {
		s.logger.Warn("image sources: unlink failed", zap.String("source", source.Name), zap.Error(err))
		return
	}
	for _, listed := range followers {
		app, err := s.appRepo.FindByID(ctx, listed.ID, listed.TenantID)
		if err == nil {
			app.Workload.SourceAppID, app.Workload.KeepInStep = "", nil
			app.Source.Type = models.SourceTypeRegistry
			err = s.appRepo.Update(ctx, app, listed.TenantID)
		}
		if err != nil {
			s.logger.Warn("image sources: unlink failed", zap.String("app", listed.Name), zap.Error(err))
		}
	}
}
