package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

type AppService struct {
	appRepo      ports.AppRepository
	k8sService   ports.KubernetesService
	crClient     ports.KubeOperaAppClient
	cache        ports.CacheService
	metrics      ports.MetricsService
	strategyRepo ports.StrategyRepository
	logger       *zap.Logger
	// deployEvents is optional (nil = not recorded); see WithDeployEvents.
	deployEvents ports.DeployEventRepository
	// deployPublisher is optional (nil = not published); see
	// WithDeployEventPublisher.
	deployPublisher ports.DeployEventPublisher
	// sealer is optional (nil = secret variables stored as given); see
	// WithSecretSealer.
	sealer ports.SecretSealer
}

// WithDeployEventPublisher also announces every recorded change on the
// message bus as app.deployed. The bus message and the stored event share
// one ID, so consumers can de-duplicate between the bus and
// /internal/v1/deploy-events.
func (s *AppService) WithDeployEventPublisher(p ports.DeployEventPublisher) *AppService {
	s.deployPublisher = p
	return s
}

// WithDeployEvents records who changed each app and how. Recording is a
// side effect: a failed write is logged and never fails the change itself.
func (s *AppService) WithDeployEvents(repo ports.DeployEventRepository) *AppService {
	s.deployEvents = repo
	return s
}

// recordDeploy writes a DeployEvent for a change that has already been
// applied. Never returns an error -- attribution must not break deploys.
func (s *AppService) recordDeploy(ctx context.Context, app *models.App, kind models.DeployKind, detail map[string]any) {
	if (s.deployEvents == nil && s.deployPublisher == nil) || app == nil {
		return
	}
	e := newDeployEvent(ctx, app, kind, detail)
	if s.deployEvents != nil {
		if err := s.deployEvents.Record(ctx, e); err != nil {
			s.logger.Warn("failed to record deploy event", zap.String("app", app.ID), zap.String("kind", string(kind)), zap.Error(err))
		}
	}
	// Published even if recording failed: the bus and the stored feed are
	// independent channels, and each consumer uses one or both.
	if s.deployPublisher != nil {
		s.deployPublisher.PublishDeployed(ctx, e)
	}
}

func newDeployEvent(ctx context.Context, app *models.App, kind models.DeployKind, detail map[string]any) *models.DeployEvent {
	actor := models.ActorFrom(ctx)
	if app.Source.Type != "" {
		// Where the app's image comes from, so the feed can say how a deploy
		// happened even after the app is gone.
		withSource := make(map[string]any, len(detail)+1)
		for k, v := range detail {
			withSource[k] = v
		}
		withSource["source"] = string(app.Source.Type)
		detail = withSource
	}
	return &models.DeployEvent{
		ID:           uuid.New().String(),
		CreatedAt:    time.Now().UTC(),
		AppID:        app.ID,
		AppName:      app.Name,
		TenantID:     app.TenantID,
		CloudSpaceID: app.CloudSpaceID,
		Kind:         kind,
		Version:      app.Version,
		Image:        app.Image,
		Commit:       app.Source.Commit,
		ActorKind:    actor.Kind,
		ActorID:      actor.ID,
		ActorEmail:   actor.Email,
		Detail:       detail,
	}
}

func NewAppService(
	appRepo ports.AppRepository,
	k8sService ports.KubernetesService,
	crClient ports.KubeOperaAppClient,
	cache ports.CacheService,
	metrics ports.MetricsService,
	strategyRepo ports.StrategyRepository,
	logger *zap.Logger,
) *AppService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &AppService{
		appRepo:      appRepo,
		k8sService:   k8sService,
		crClient:     crClient,
		cache:        cache,
		metrics:      metrics,
		strategyRepo: strategyRepo,
		logger:       logger,
	}
}

func (s *AppService) CreateApp(ctx context.Context, app *models.App, registry *ports.RegistryCredentials) error {
	// Validate business rules
	if app.Name == "" {
		return pkgerrors.NewValidationError("app name is required")
	}

	// Reject a duplicate name outright rather than silently creating a
	// second row -- confirmed live: repeated/confused wizard submissions
	// (a stuck-looking dialog, a double click, retrying after an unclear
	// result) each created their own DB row for "the same application",
	// even though Kubernetes itself would only ever end up with one real
	// CR (app.Namespace == app.Name, and a second Create 409s). Namespace
	// is an exact-match filter (unlike Search's ILIKE), so this reuses
	// FindAll rather than adding a new query.
	if existing, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{
		CloudSpaceID: app.CloudSpaceID,
		Namespace:    app.Namespace,
		PerPage:      1,
	}); err == nil && len(existing) > 0 {
		return pkgerrors.NewValidationError(fmt.Sprintf("an app named %q already exists in this Cloud Space", app.Name))
	}

	// The name check above is per cloudspace, but the app's CR is named
	// after the app alone, so the same name in another cloudspace or
	// environment collides there. Refuse now, before anything is saved,
	// instead of saving an app that can never be deployed.
	if s.crClient != nil {
		if err := s.crClient.CheckAppNameFree(ctx, app); err != nil {
			if errors.Is(err, ports.ErrAppNameTaken) {
				return pkgerrors.NewConflictError(appNameTakenMessage(app.Name))
			}
			return fmt.Errorf("check app name: %w", err)
		}
	}

	if err := s.prepareManagedQueue(ctx, app); err != nil {
		return err
	}
	if err := s.attachManagedQueue(ctx, app); err != nil {
		return err
	}
	if err := s.prepareEnvVars(ctx, app, nil); err != nil {
		return err
	}
	if err := checkQueueConnection(app); err != nil {
		return err
	}

	// Set initial values
	app.Status = models.AppStatusCreating
	app.Health = models.HealthHealthy
	app.CreatedAt = time.Now()
	app.UpdatedAt = time.Now()

	// Save to database
	if err := s.appRepo.Create(ctx, app); err != nil {
		return fmt.Errorf("failed to create app: %w", err)
	}

	// Persist the deployment strategy row atomically with the app itself
	// (an upsert, so it's fine that no row exists yet) -- this is what
	// lets the wizard specify strategy config in the same POST /apps call
	// instead of a separate follow-up PUT /deployment-strategy, matching
	// how Configuration is folded in above. Non-fatal: GetStrategy already
	// falls back to a default rolling strategy when no row exists, so a
	// write failure here shouldn't roll back an otherwise-successful
	// creation.
	if s.strategyRepo != nil && app.DeploymentStrategy != nil {
		if err := s.strategyRepo.Update(ctx, app.ID, app.DeploymentStrategy); err != nil {
			s.logger.Warn("failed to persist deployment strategy, app created with default strategy",
				zap.String("app", app.Name), zap.Error(err))
		}
	}

	// Trigger GitOps sync via app-controller (non-fatal — app is persisted
	// regardless; a failed CR create can still be retried, e.g. once a
	// status-polling mechanism exists to surface and re-drive it).
	//
	// When crClient is configured, this is the ONLY path that creates
	// anything -- the direct k8sService.CreateDeployment fallback below is
	// skipped entirely. Running both was a real, live tenant-isolation bug:
	// that fallback uses this service's own host-cluster identity, landing
	// apps in the platform's own cluster instead of the tenant's vCluster,
	// and fighting the GitOps-managed Deployment for ownership of the same
	// object whenever both happened to be configured together.
	if s.crClient != nil {
		if err := s.crClient.CreateKubeOperaApp(ctx, app, registry); err != nil {
			s.logger.Warn("failed to create KubeOperaApp CR, app persisted but GitOps sync skipped",
				zap.String("app", app.Name), zap.Error(err))
		}
	} else if s.k8sService != nil {
		// Dev/local fallback only -- no app-controller/Flux configured to
		// resolve a tenant's vCluster, so this is the best any deployment
		// can do without it.
		if err := s.k8sService.CreateDeployment(ctx, app); err != nil {
			// Rollback database
			_ = s.appRepo.Delete(ctx, app.ID, app.TenantID)
			return fmt.Errorf("failed to create k8s deployment: %w", err)
		}
	}

	// Clear cache
	if s.cache != nil {
		_ = s.cache.Delete(ctx, "apps:list")
	}

	// Record metrics
	if s.metrics != nil && app.DeploymentStrategy != nil {
		s.metrics.RecordDeployment(app.ID, string(app.DeploymentStrategy.Type), true)
	}

	s.recordDeploy(ctx, app, models.DeployKindCreate, nil)
	return nil
}

func (s *AppService) GetApp(ctx context.Context, id, tenantID string) (*models.App, error) {
	app, err := s.getAppSynced(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	// Cache the result (best-effort)
	if s.cache != nil {
		_ = s.cache.Set(ctx, fmt.Sprintf("app:%s", id), app.ID, 300) // 5 minutes
	}

	return app, nil
}

// getAppSynced fetches an app from Postgres and, when a KubernetesService is
// configured, overlays live status/health/replicas from the real Deployment
// -- persisting the merge back to Postgres whenever status or health has
// actually drifted. Without this, models.App.Status only ever gets written
// once, at creation ("creating"), and never legitimately transitions --
// which permanently blocks CanBeDeleted()/the update guard for every app
// ever created, since DeleteApp/UpdateApp read the raw DB row directly.
// GetApp's live-status derivation used to do this in memory only, discarded
// after the response was sent; routing DeleteApp/UpdateApp through this same
// helper is what lets them see reality instead of a permanently stale value.
func (s *AppService) getAppSynced(ctx context.Context, id, tenantID string) (*models.App, error) {
	app, err := s.appRepo.FindByID(ctx, id, tenantID)
	if err != nil {
		return nil, pkgerrors.NewNotFoundError("app not found")
	}
	s.syncAppStatus(ctx, app, tenantID)
	return app, nil
}

// syncAppStatus overlays live status/health/replicas from the real
// Deployment onto an already-fetched app (mutating it in place) and
// persists the merge whenever it actually drifted. Factored out of
// getAppSynced so ListApps can apply the same sync to every row it
// returns -- confirmed live: apps.status was staying "creating" for days
// in every list view (tenant dashboard, vCluster detail page's Applications
// section) because only the single-app GetApp path ever synced it.
func (s *AppService) syncAppStatus(ctx context.Context, app *models.App, tenantID string) {
	if s.k8sService == nil {
		return
	}

	k8sApp, err := s.liveStatus(ctx, app)
	if err != nil || k8sApp == nil {
		// No live workload yet -- still genuinely creating, GitOps couldn't
		// produce one, or CR creation failed at birth (see CreateApp's
		// non-fatal crClient error path). Only the last leaves the row
		// untouched; models.App.IsStuckCreating bounds how long that can
		// block deletion.
		if s.gitOpsFailedAtBirth(ctx, app) {
			s.persistStatus(ctx, app, models.AppStatusError, models.HealthUnhealthy, tenantID)
		}
		return
	}

	app.Replicas = k8sApp.Replicas
	if app.Status == k8sApp.Status && app.Health == k8sApp.Health {
		return // no drift, skip the write
	}
	s.persistStatus(ctx, app, k8sApp.Status, k8sApp.Health, tenantID)
}

func (s *AppService) persistStatus(ctx context.Context, app *models.App, status models.AppStatus, health models.HealthStatus, tenantID string) {
	app.Status = status
	app.Health = health
	if err := s.appRepo.Update(ctx, app, tenantID); err != nil {
		s.logger.Warn("failed to persist live status sync",
			zap.String("app", app.ID), zap.Error(err))
	}
}

// gitOpsFailedAtBirth reports a creating app whose KubeOperaApp CR is Failed:
// no workload is coming until the app changes, so it must stop counting as
// creating, which blocks edits and deletion. A live workload overrides the
// error as soon as a later change produces one.
func (s *AppService) gitOpsFailedAtBirth(ctx context.Context, app *models.App) bool {
	if s.crClient == nil || app.Status != models.AppStatusCreating {
		return false
	}
	cr, err := s.crClient.GetKubeOperaAppStatus(ctx, app.Name, app.Namespace, app.ID)
	if errors.Is(err, ports.ErrAppNameTaken) {
		// Saved before the name check existed: it will never deploy, and
		// must be deletable straight away.
		return true
	}
	return err == nil && cr != nil && cr.Phase == "Failed"
}

// appNameTakenMessage is what a person sees when an app's name is held by
// another app on the platform.
func appNameTakenMessage(name string) string {
	return fmt.Sprintf("Another app on the platform is already called %q. App names are shared across all cloudspaces and environments for now, so choose a different name.", name)
}

// liveStatus reads the object the app's kind runs as: a Deployment for web
// apps and workers, a CronJob for cron and on-demand jobs, a Job for
// job-on-deploy. nil, nil means it can't be read here.
func (s *AppService) liveStatus(ctx context.Context, app *models.App) (*models.App, error) {
	kind := app.EffectiveKind()
	if kind == models.AppKindManagedQueue {
		reader, ok := s.k8sService.(ports.ManagedQueueReader)
		if !ok {
			return nil, nil
		}
		return reader.GetStatefulSetStatus(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	}
	if !kind.IsBatch() {
		return s.k8sService.GetDeployment(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	}
	batch, ok := s.k8sService.(ports.BatchStatusReader)
	if !ok {
		return nil, nil
	}
	if kind == models.AppKindJobOnDeploy {
		live, err := batch.GetJobStatus(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
		if err != nil || live == nil {
			return live, err
		}
		// A Job built from an older spec: its result is the last release's,
		// and this release hasn't run yet.
		if live.LiveRevision != models.WorkloadRevision(app) {
			live.Status, live.Health = models.AppStatusDeploying, models.HealthHealthy
		}
		return live, nil
	}
	return batch.GetCronJobStatus(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
}

// errNotForJobs is returned by the Deployment-only actions (scale, stop,
// start, restart) for kinds that run to completion.
func errNotForJobs(action string) error {
	return pkgerrors.NewValidationError(action + " isn't available for scheduled and one-off jobs: pause the schedule or run the job instead")
}

func (s *AppService) ListApps(ctx context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	apps, total, err := s.appRepo.FindAll(ctx, filter)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list apps: %w", err)
	}

	if s.k8sService != nil && len(apps) > 0 {
		var wg sync.WaitGroup
		for _, app := range apps {
			wg.Add(1)
			go func(app *models.App) {
				defer wg.Done()
				s.syncAppStatus(ctx, app, filter.TenantID)
			}(app)
		}
		wg.Wait()
	}

	return apps, total, nil
}

// CountApps returns how many apps a tenant has, without the per-app live
// status sync ListApps does (used for plan-limit checks).
func (s *AppService) CountApps(ctx context.Context, tenantID string) (int, error) {
	_, total, err := s.appRepo.FindAll(ctx, ports.AppFilter{TenantID: tenantID, Page: 1, PerPage: 1})
	if err != nil {
		return 0, fmt.Errorf("failed to count apps: %w", err)
	}
	return total, nil
}

func (s *AppService) UpdateApp(ctx context.Context, app *models.App, tenantID string) error {
	return s.updateApp(ctx, app, tenantID, false)
}

// updateApp is UpdateApp; syncingImage says the change comes from the app's
// image source, the only thing that may set the image of an app following one.
func (s *AppService) updateApp(ctx context.Context, app *models.App, tenantID string, syncingImage bool) error {
	existing, err := s.getAppSynced(ctx, app.ID, tenantID)
	if err != nil {
		return err
	}

	// Refused rather than allowed through, since the next sync would undo it
	// (an image from CI, or a rollback). Changing the link itself is fine.
	if !syncingImage && existing.Image != app.Image && existing.FollowsImage() && app.FollowsImage() &&
		existing.Workload.SourceAppID == app.Workload.SourceAppID {
		return pkgerrors.NewConflictError("this service keeps in step with another app's image: change that app, or turn off keep in step")
	}

	// Business rule: can't update creating apps
	if existing.Status == models.AppStatusCreating {
		return pkgerrors.NewValidationError("cannot update app while creating")
	}

	if err := checkManagedQueueEdit(existing, app); err != nil {
		return err
	}
	if err := s.prepareEnvVars(ctx, app, existing.Configuration.EnvVars); err != nil {
		return err
	}
	if err := checkQueueConnection(app); err != nil {
		return err
	}

	app.UpdatedAt = time.Now()
	changes := describeAppChanges(existing, app)

	// Update database
	if err := s.appRepo.Update(ctx, app, tenantID); err != nil {
		return fmt.Errorf("failed to update app: %w", err)
	}

	// Sync the change to the vCluster the same way CreateApp does: GitOps
	// CR update when configured, direct host-cluster Deployment update
	// only as the dev/local fallback. Before UpdateKubeOperaApp existed,
	// this was the actual reason a post-creation domain/resources/env-var
	// edit never reached a GitOps-deployed app at all -- CreateKubeOperaApp
	// only ever runs once, at creation.
	if s.crClient != nil {
		if err := s.crClient.UpdateKubeOperaApp(ctx, app); err != nil {
			return fmt.Errorf("failed to update KubeOperaApp CR: %w", err)
		}
	} else if s.k8sService != nil {
		if err := s.k8sService.UpdateDeployment(ctx, app); err != nil {
			return fmt.Errorf("failed to update k8s deployment: %w", err)
		}
	}

	// Clear cache
	if s.cache != nil {
		_ = s.cache.Delete(ctx, fmt.Sprintf("app:%s", app.ID))
		_ = s.cache.Delete(ctx, "apps:list")
	}

	if app.TenantID == "" {
		app.TenantID = existing.TenantID
	}
	kind, detail := models.DeployKindFrom(ctx, models.DeployKindUpdate)
	s.recordDeploy(ctx, app, kind, changes.addTo(detail))
	return nil
}

// UpdateAppDomain persists the AI Advisor's domain classification for an
// app. Deliberately narrower than UpdateApp -- it touches only the
// domain_type/business_description columns and never calls s.k8sService,
// since a classification change has no cluster-state implications.
func (s *AppService) UpdateAppDomain(ctx context.Context, id, tenantID, domainType, businessDescription string) (*models.App, error) {
	if _, err := s.appRepo.FindByID(ctx, id, tenantID); err != nil {
		return nil, pkgerrors.NewNotFoundError("app not found")
	}

	if err := s.appRepo.UpdateDomain(ctx, id, tenantID, domainType, businessDescription); err != nil {
		return nil, fmt.Errorf("failed to update app domain: %w", err)
	}

	if s.cache != nil {
		_ = s.cache.Delete(ctx, fmt.Sprintf("app:%s", id))
	}

	return s.appRepo.FindByID(ctx, id, tenantID)
}

func (s *AppService) DeleteApp(ctx context.Context, id, tenantID string) error {
	app, err := s.getAppSynced(ctx, id, tenantID)
	if err != nil {
		return err
	}

	if err := s.checkManagedQueueUnused(ctx, app); err != nil {
		return err
	}

	// Business rule -- IsStuckCreating bounds how long a CR that failed to
	// create at birth (see CreateApp's non-fatal crClient error path) can
	// block deletion forever, since getAppSynced has no live Deployment to
	// ever observe for such an app.
	if !app.CanBeDeleted() && !app.IsStuckCreating(time.Now()) {
		return pkgerrors.NewValidationError("cannot delete app while creating")
	}

	// GitOps-managed apps: delete the KubeOperaApp CR so app-controller/Flux
	// stop managing it, mirroring CreateApp/UpdateApp's crClient-first,
	// k8sService-fallback shape. k8sService.DeleteDeployment is host-cluster-
	// only (see ports.KubernetesService's doc comment) and was never valid
	// here once a real tenant vCluster is in play -- it stays as the dev/
	// local-only fallback.
	if s.crClient != nil {
		if err := s.crClient.DeleteKubeOperaApp(ctx, app.Name, app.Namespace, app.ID); err != nil {
			return fmt.Errorf("failed to delete KubeOperaApp CR: %w", err)
		}
	} else if s.k8sService != nil {
		if err := s.k8sService.DeleteDeployment(ctx, app.Namespace, app.Name); err != nil {
			return fmt.Errorf("failed to delete k8s deployment: %w", err)
		}
	}

	// Delete from database
	if err := s.appRepo.Delete(ctx, id, tenantID); err != nil {
		return fmt.Errorf("failed to delete app: %w", err)
	}

	// Clear cache
	if s.cache != nil {
		_ = s.cache.Delete(ctx, fmt.Sprintf("app:%s", id))
		_ = s.cache.Delete(ctx, "apps:list")
	}

	s.unlinkImageSource(ctx, app)

	// Stored as well as announced: the feed is the audit trail, so it records
	// that the app went and who removed it, and incident-manager closes
	// whatever the app left open.
	s.recordDeploy(ctx, app, models.DeployKindDelete, nil)

	return nil
}

func (s *AppService) ScaleApp(ctx context.Context, id string, replicas int, tenantID string) error {
	app, err := s.appRepo.FindByID(ctx, id, tenantID)
	if err != nil {
		// Match guide semantics: not-found is a domain error
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return pkgerrors.NewNotFoundError("app not found")
		}
		return err
	}
	if app.EffectiveKind() == models.AppKindManagedQueue {
		return pkgerrors.NewValidationError("A managed queue runs as one instance, which can't be scaled or restarted")
	}
	if app.EffectiveKind() == models.AppKindQueueWorker {
		return pkgerrors.NewValidationError("A queue worker's instances follow its queue. Change its fewest and most instances instead")
	}
	if app.EffectiveKind().IsBatch() {
		return errNotForJobs("Scaling")
	}

	// Scale in Kubernetes
	if s.k8sService != nil {
		if err := s.k8sService.ScaleDeployment(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name, int32(replicas)); err != nil {
			return fmt.Errorf("failed to scale deployment: %w", err)
		}
	}

	// Update app
	app.Replicas.Desired = replicas
	app.UpdatedAt = time.Now()

	if err := s.appRepo.Update(ctx, app, tenantID); err != nil {
		return fmt.Errorf("failed to update app: %w", err)
	}

	// Clear cache
	if s.cache != nil {
		_ = s.cache.Delete(ctx, fmt.Sprintf("app:%s", id))
	}

	s.recordDeploy(ctx, app, models.DeployKindScale, map[string]any{"replicas": replicas})
	return nil
}

func (s *AppService) RestartApp(ctx context.Context, id, tenantID string) error {
	app, err := s.appRepo.FindByID(ctx, id, tenantID)
	if err != nil {
		return pkgerrors.NewNotFoundError("app not found")
	}
	if app.EffectiveKind() == models.AppKindManagedQueue {
		return pkgerrors.NewValidationError("A managed queue runs as one instance, which can't be scaled or restarted")
	}
	if app.EffectiveKind().IsBatch() {
		return errNotForJobs("Restarting")
	}

	// Restart in Kubernetes
	if s.k8sService != nil {
		if err := s.k8sService.RestartDeployment(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name); err != nil {
			return fmt.Errorf("failed to restart deployment: %w", err)
		}
	}

	return nil
}
