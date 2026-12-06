package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/entitlements"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/validator"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/utils"
)

type AppHandler struct {
	runs       *services.RunService
	appService *services.AppService
	k8sService ports.KubernetesService
	crClient   ports.KubeOperaAppClient
	metrics    ports.MetricsService
	// live serves the Metrics tab from Prometheus (WithLiveMetrics); nil
	// falls back to metrics, which has no time-series backend.
	live         liveAppMetrics
	logger       *zap.Logger
	entitlements *entitlements.Client
	// backgroundServices lets CreateApp accept the background kinds
	// (BACKGROUND_SERVICES=on). Existing background services can always be
	// edited.
	backgroundServices bool
	queueWorkers       bool
	managedQueues      bool
	// cloudSpaces says which tenant owns a cloudspace, so an app a super
	// admin creates is saved under that tenant. Nil leaves the token's
	// tenant (tests and deployments without auth-service).
	cloudSpaces CloudSpaceOwners
}

// WithCloudSpaceOwners lets CreateApp file a super admin's app under the
// tenant that owns its cloudspace.
func (h *AppHandler) WithCloudSpaceOwners(owners CloudSpaceOwners) *AppHandler {
	h.cloudSpaces = owners
	return h
}

// WithManagedQueues lets CreateApp accept managed queues.
func (h *AppHandler) WithManagedQueues(enabled bool) *AppHandler {
	h.managedQueues = enabled
	return h
}

// WithQueueWorkers lets CreateApp accept queue workers.
func (h *AppHandler) WithQueueWorkers(enabled bool) *AppHandler {
	h.queueWorkers = enabled
	return h
}

// WithBackgroundServices lets CreateApp accept apps of the background kinds.
func (h *AppHandler) WithBackgroundServices(enabled bool) *AppHandler {
	h.backgroundServices = enabled
	return h
}

// WithEntitlements enables billing plan enforcement on CreateApp.
// WithRuns turns on run history, Run now and cancel for jobs.
func (h *AppHandler) WithRuns(runs *services.RunService) *AppHandler {
	h.runs = runs
	return h
}

func (h *AppHandler) WithEntitlements(client *entitlements.Client) *AppHandler {
	h.entitlements = client
	return h
}

func NewAppHandler(
	appService *services.AppService,
	k8sService ports.KubernetesService,
	crClient ports.KubeOperaAppClient,
	metrics ports.MetricsService,
	logger *zap.Logger,
) *AppHandler {
	return &AppHandler{
		appService: appService,
		k8sService: k8sService,
		crClient:   crClient,
		metrics:    metrics,
		logger:     logger,
	}
}

func (h *AppHandler) ListApps(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))

	filter := ports.AppFilter{
		Status:       r.URL.Query().Get("status"),
		Cluster:      r.URL.Query().Get("cluster"),
		Search:       r.URL.Query().Get("search"),
		Page:         page,
		PerPage:      perPage,
		TenantID:     middleware.GetTenantID(r.Context()),
		CloudSpaceID: r.URL.Query().Get("cloud_space_id"),
		Namespace:    r.URL.Query().Get("namespace"),
		TenantCRName: r.URL.Query().Get("tenant_cr_name"),
		Kind:         r.URL.Query().Get("kind"),
	}

	apps, total, err := h.appService.ListApps(r.Context(), filter)
	if err != nil {
		h.handleError(w, r, err, "Failed to list apps")
		return
	}
	render.JSON(w, r, map[string]interface{}{"apps": apps, "total": total})
}

func (h *AppHandler) GetApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}
	render.JSON(w, r, map[string]interface{}{"app": app})
}

func (h *AppHandler) CreateApp(w http.ResponseWriter, r *http.Request) {
	var req dto.CreateAppRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := validator.ValidateStruct(&req); err != nil {
		h.sendError(w, r, "Validation failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	kind, ok := models.ParseAppKind(req.Kind)
	if !ok {
		h.sendError(w, r, "Unknown kind: use web, worker, queue-worker, managed-queue, cron, job or job-on-deploy", http.StatusBadRequest)
		return
	}
	if kind != models.AppKindWeb && !h.backgroundServices {
		h.sendError(w, r, "Background services aren't available yet", http.StatusBadRequest)
		return
	}
	if kind == models.AppKindQueueWorker && !h.queueWorkers {
		h.sendError(w, r, "Queue workers aren't available yet", http.StatusBadRequest)
		return
	}
	if kind == models.AppKindManagedQueue && !h.managedQueues {
		h.sendError(w, r, "Managed queues aren't available yet", http.StatusBadRequest)
		return
	}
	workload, err := services.PrepareWorkload(kind, req.Workload)
	if err != nil {
		h.handleError(w, r, err, "Invalid workload")
		return
	}
	tenantID, ok := h.createTenant(w, r, req.CloudSpaceID)
	if !ok {
		return
	}
	image := buildImageRef(req.Registry, req.ImageName, req.ImageTag)
	if kind == models.AppKindManagedQueue {
		image = models.ManagedQueueImage // the service sets everything about it
	}
	// The source app decides the image, whatever the request's image fields say.
	var imageSource *models.App
	if workload != nil && workload.SourceAppID != "" {
		imageSource, err = h.appService.ImageSourceFor(r.Context(), &models.App{CloudSpaceID: req.CloudSpaceID, TenantCRName: req.TenantCRName},
			workload.SourceAppID, tenantID)
		if err != nil {
			h.handleError(w, r, err, "Invalid image source")
			return
		}
		image = imageSource.Image
	}
	if image == "" {
		// Nothing can run without one: manifest generation would fail after
		// the app was already created.
		h.sendError(w, r, "image_name is required: choose an image, or build from your repository first", http.StatusBadRequest)
		return
	}

	config := models.Configuration{Port: 80}
	if kind != models.AppKindWeb {
		config.Port = 0
	}
	if req.Configuration != nil {
		config = *req.Configuration
		if config.Port == 0 && kind == models.AppKindWeb {
			config.Port = 80
		}
	}
	if kind != models.AppKindWeb {
		// Background services have no public address, and jobs don't scale.
		config.Domain, config.TLS, config.TLSIssuer = "", false, ""
		if kind.IsBatch() || kind == models.AppKindQueueWorker {
			config.Autoscaling = models.Autoscaling{}
		}
	}

	strategyConfig := models.StrategyConfig{}
	if req.DeploymentStrategyConfig != nil {
		b, err := json.Marshal(req.DeploymentStrategyConfig)
		if err != nil {
			h.sendError(w, r, "Invalid deployment_strategy_config", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(b, &strategyConfig); err != nil {
			h.sendError(w, r, "Invalid deployment_strategy_config", http.StatusBadRequest)
			return
		}
	}

	allowed, reportUsage := h.allowedByPlan(w, r, config.Domain)
	if !allowed {
		return
	}

	app := &models.App{
		ID:           utils.GenerateID("app"),
		Name:         req.Name,
		Cluster:      req.Cluster,
		Namespace:    req.Name,
		Status:       models.AppStatusCreating,
		TenantID:     tenantID,
		CloudSpaceID: req.CloudSpaceID,
		TenantCRName: req.TenantCRName,
		// buildImageRef derives the runnable image reference from the same
		// Registry/ImageName/ImageTag fields already carried below -- the
		// wizard never sends a pre-joined image string, and every manifest
		// builder (buildDeploymentSpec, appToCRSpec) reads this top-level
		// field, not Source, so it must be populated for a deploy to
		// actually run anything.
		Image: image,
		Source: models.Source{
			Type:       models.SourceType(req.SourceType),
			Repository: req.Repository,
			Branch:     req.Branch,
			Registry:   req.Registry,
			ImageName:  req.ImageName,
			ImageTag:   req.ImageTag,
		},
		Configuration: config,
		Kind:          kind,
		Workload:      workload,
		DeploymentStrategy: &models.DeploymentStrategy{
			Type: func() models.StrategyType {
				// Canary and blue-green shift traffic, which background
				// services don't receive.
				if req.DeploymentStrategy == "" || kind != models.AppKindWeb {
					return models.StrategyRolling
				}
				return models.StrategyType(req.DeploymentStrategy)
			}(),
			Config: strategyConfig,
		},
	}

	var registryCreds *ports.RegistryCredentials
	if req.RegistryUsername != "" || req.RegistryPassword != "" {
		registryCreds = &ports.RegistryCredentials{
			Registry: req.Registry,
			Username: req.RegistryUsername,
			Password: req.RegistryPassword,
		}
	}
	if imageSource != nil {
		app.Source = models.Source{Type: models.SourceTypeApp}
		if app.TenantCRName == "" {
			app.TenantCRName = imageSource.TenantCRName
		}
		registryCreds = &ports.RegistryCredentials{CopyFromNamespace: imageSource.Namespace, CopyFromApp: imageSource.Name}
	}

	if err := h.appService.CreateApp(r.Context(), app, registryCreds); err != nil {
		h.handleError(w, r, err, "Failed to create app")
		return
	}
	reportUsage()

	render.Status(r, http.StatusCreated)
	render.JSON(w, r, map[string]interface{}{"app": app})
}

// buildImageRef joins an app's image fields into the single reference string
// every manifest builder expects. A github-source app passes its finished
// build's image, so an empty imageName yields an empty ref only for a request
// with no image at all, which CreateApp rejects.
func buildImageRef(registry, imageName, imageTag string) string {
	if imageName == "" {
		return ""
	}
	tag := imageTag
	if tag == "" {
		tag = "latest"
	}
	if registry != "" {
		return strings.TrimSuffix(registry, "/") + "/" + imageName + ":" + tag
	}
	return imageName + ":" + tag
}

func (h *AppHandler) UpdateApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")

	var req dto.CreateAppRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := validator.ValidateStruct(&req); err != nil {
		h.sendError(w, r, "Validation failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Fetch existing to preserve fields not in the request DTO
	existing, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	existing.Name = req.Name
	existing.Cluster = req.Cluster
	existing.Source.Type = models.SourceType(req.SourceType)
	existing.Source.Repository = req.Repository
	existing.Source.Branch = req.Branch
	if existing.DeploymentStrategy == nil {
		existing.DeploymentStrategy = &models.DeploymentStrategy{}
	}
	if req.DeploymentStrategy != "" {
		existing.DeploymentStrategy.Type = models.StrategyType(req.DeploymentStrategy)
	}

	if err := h.appService.UpdateApp(r.Context(), existing, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to update app")
		return
	}

	render.JSON(w, r, dto.SuccessResponse{
		Message: "App updated",
		Data:    existing,
	})
}

func (h *AppHandler) PatchAppDomain(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")

	var req dto.UpdateDomainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := validator.ValidateStruct(&req); err != nil {
		h.sendError(w, r, "Validation failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	app, err := h.appService.UpdateAppDomain(r.Context(), appID, middleware.GetTenantID(r.Context()), req.DomainType, req.BusinessDescription)
	if err != nil {
		h.handleError(w, r, err, "Failed to update app domain")
		return
	}

	render.JSON(w, r, dto.SuccessResponse{
		Message: "App domain updated",
		Data:    app,
	})
}

func (h *AppHandler) DeleteApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if err := h.appService.DeleteApp(r.Context(), appID, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to delete app")
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "App deleted successfully"})
}

func (h *AppHandler) RestartApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if err := h.appService.RestartApp(r.Context(), appID, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to restart app")
		return
	}
	render.JSON(w, r, dto.SuccessResponse{
		Message: "App restarted",
		Data:    map[string]string{"app_id": appID},
	})
}

func (h *AppHandler) ScaleApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	var req dto.ScaleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "Invalid request", http.StatusBadRequest)
		return
	}

	if err := h.appService.ScaleApp(r.Context(), appID, req.Replicas, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to scale app")
		return
	}
	render.JSON(w, r, dto.SuccessResponse{
		Message: "Scaling initiated",
		Data:    map[string]int{"replicas": req.Replicas},
	})
}

func (h *AppHandler) StopApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if err := h.appService.ScaleApp(r.Context(), appID, 0, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to stop app")
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "App stopped"})
}

func (h *AppHandler) StartApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	// Default to 1 replica when (re)starting
	if err := h.appService.ScaleApp(r.Context(), appID, 1, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to start app")
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "App started"})
}

// liveAppMetrics is services.MonitoringMetricsService.AppLiveMetrics.
type liveAppMetrics interface {
	AppLiveMetrics(ctx context.Context, app *models.App) (*models.Metrics, error)
}

// WithLiveMetrics serves GET /apps/{appId}/metrics from Prometheus.
func (h *AppHandler) WithLiveMetrics(live liveAppMetrics) *AppHandler {
	h.live = live
	return h
}

func (h *AppHandler) GetMetrics(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if h.live != nil {
		app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
		if err != nil {
			h.handleError(w, r, err, "App not found")
			return
		}
		metrics, err := h.live.AppLiveMetrics(r.Context(), app)
		if err != nil {
			h.handleError(w, r, err, "Failed to get metrics")
			return
		}
		render.JSON(w, r, map[string]interface{}{"metrics": metrics})
		return
	}
	if h.metrics == nil {
		render.JSON(w, r, map[string]interface{}{"metrics": nil})
		return
	}

	metrics, err := h.metrics.GetMetrics(r.Context(), appID)
	if err != nil {
		h.handleError(w, r, err, "Failed to get metrics")
		return
	}
	render.JSON(w, r, map[string]interface{}{"metrics": metrics})
}

// externalDNSResolver looks up apps.kubeopera.io hostnames against a public
// resolver instead of the pod's own /etc/resolv.conf.
//
// Originally added on a hypothesis (2026-08-28) that the VPC's own DNS
// resolver was negative-caching a brand-new record. Re-tested live
// 2026-09-01 with a fresh app end to end: the actual dominant latency is
// cert-manager's DNS-01 challenge itself (Route53 TXT propagation + Let's
// Encrypt validation) -- ~150-170s from Deployment-ready to a trusted cert
// existing at all, confirmed by watching the Certificate/Challenge/Order
// resources directly, comfortably inside the wizard's 4-minute poll
// timeout on its own. The negative-cache theory was NOT confirmed on
// retest: an external resolver (8.8.8.8) returned no record at all for a
// brand-new hostname while the in-cluster resolver already had one, the
// opposite of what the theory predicted. Left in place as a harmless,
// plausible defense against a real but unconfirmed edge case rather than
// reverted -- if reachability checks ever look slow again, check
// Certificate/Challenge/Order status first, not DNS.
var externalDNSResolver = &net.Resolver{
	PreferGo: true,
	Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		d := net.Dialer{Timeout: 3 * time.Second}
		return d.DialContext(ctx, network, "8.8.8.8:53")
	},
}

// deployReachabilityClient never skips certificate verification -- the
// whole point of this check is proving the cert cert-manager issued is
// actually trusted by a real client, not just present. DialContext
// resolves via externalDNSResolver rather than the transport's default
// (system) resolver -- see that var's comment for why. TLS SNI/hostname
// verification is unaffected: only which IP gets dialed changes, the
// hostname used for the handshake still comes from the request's own URL.
// ProbeAppDomain reports whether an app answers at its address, by the same
// test deploy-status uses: a trusted certificate and any answer below 500.
func ProbeAppDomain(ctx context.Context, host string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host, nil)
	if err != nil {
		return false
	}
	resp, err := deployReachabilityClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode < 500
}

var deployReachabilityClient = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := externalDNSResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("external DNS lookup for %s failed: %w", host, err)
			}
			d := net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	},
}

// DeployStatus composes what the wizard's polling UI needs to show
// "Creating -> Syncing -> Starting -> Verifying reachability -> Ready":
// KubeOperaApp.status.phase == "Ready" only means app-controller pushed
// manifests and created Flux's GitRepository/Kustomization -- it says
// nothing about whether the app is actually running or reachable. Confirmed
// live this session: all three have to be checked separately, in this
// order, to know the app truly works end to end.
type DeployStatus struct {
	Phase            string `json:"phase"` // creating | syncing | starting | verifying | ready | failed
	Message          string `json:"message"`
	GitOpsPhase      string `json:"gitops_phase,omitempty"`
	DeploymentStatus string `json:"deployment_status,omitempty"`
	DeploymentHealth string `json:"deployment_health,omitempty"`
	ReplicasReady    int    `json:"replicas_ready"`
	ReplicasDesired  int    `json:"replicas_desired"`
	Domain           string `json:"domain,omitempty"`
	Reachable        bool   `json:"reachable"`
}

// backgroundDeployPhase finishes a background service's deploy status once
// its manifests are synced. There is no address to verify: a worker is
// ready when its pods are, a cron or on-demand job once its CronJob exists,
// and a job-on-deploy when its run has finished.
func backgroundDeployPhase(app *models.App, status *DeployStatus) {
	starting := func(msg string) { status.Phase, status.Message = "starting", msg }
	ready := func(msg string) { status.Phase, status.Message = "ready", msg }

	switch app.EffectiveKind() {
	case models.AppKindManagedQueue:
		if app.Health != models.HealthHealthy || app.Replicas.Desired == 0 || app.Replicas.Ready < app.Replicas.Desired {
			starting("waiting for the queue to start")
			return
		}
		ready("running")
	case models.AppKindWorker:
		if app.Health != models.HealthHealthy || app.Replicas.Ready < app.Replicas.Desired {
			starting("waiting for pods to become ready")
			return
		}
		ready("running")
	case models.AppKindQueueWorker:
		if app.Replicas.Desired == 0 {
			ready("idle, waiting for messages")
			return
		}
		if app.Health != models.HealthHealthy || app.Replicas.Ready < app.Replicas.Desired {
			starting("waiting for pods to become ready")
			return
		}
		ready("running")
	case models.AppKindCron, models.AppKindJob:
		switch app.Status {
		case models.AppStatusScheduled, models.AppStatusPaused, models.AppStatusRunning:
		default:
			starting("waiting for the job to be created")
			return
		}
		switch {
		case app.EffectiveKind() == models.AppKindJob:
			ready("ready to run")
		case app.Status == models.AppStatusPaused:
			ready("schedule paused")
		default:
			ready(scheduleMessage(app.Workload))
		}
	case models.AppKindJobOnDeploy:
		switch app.Status {
		case models.AppStatusSucceeded:
			ready("ran successfully")
		case models.AppStatusFailed:
			status.Phase, status.Message = "failed", "the job failed: check its logs"
		case models.AppStatusCancelled:
			status.Phase, status.Message = "failed", "the run was cancelled"
		case models.AppStatusRunning:
			starting("running")
		case models.AppStatusDeploying:
			starting("waiting for the new release to apply")
		default:
			starting("waiting for the job to start")
		}
	}
}

func scheduleMessage(w *models.Workload) string {
	if w == nil || w.Schedule == "" {
		return "scheduled"
	}
	zone := w.TimeZone
	if zone == "" {
		zone = "UTC"
	}
	return fmt.Sprintf("scheduled: %s (%s)", w.Schedule, zone)
}

func (h *AppHandler) GetDeployStatus(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	background := app.EffectiveKind() != models.AppKindWeb
	domain := app.Configuration.Domain
	if domain == "" && !background {
		// Never persisted back onto the app row today -- recomputed the
		// same way appToCRSpec computed it for the actual Ingress, so this
		// can never drift from what was really provisioned.
		domain = kubernetesadapter.DefaultAppDomain(app)
	}

	status := DeployStatus{
		Phase:            "creating",
		Domain:           domain,
		ReplicasReady:    app.Replicas.Ready,
		ReplicasDesired:  app.Replicas.Desired,
		DeploymentStatus: string(app.Status),
		DeploymentHealth: string(app.Health),
	}

	if h.crClient != nil {
		gitopsStatus, err := h.crClient.GetKubeOperaAppStatus(r.Context(), app.Name, app.Namespace, app.ID)
		if errors.Is(err, ports.ErrAppNameTaken) {
			// Saved before names were checked across the platform: it can
			// never deploy, so say so instead of waiting forever.
			status.Phase = "failed"
			status.Message = fmt.Sprintf("Another app on the platform is already called %q, so this one can't be deployed. Delete it and deploy again under a different name.", app.Name)
			render.JSON(w, r, status)
			return
		}
		if err != nil {
			status.Phase = "creating"
			status.Message = "waiting for GitOps sync to start"
			render.JSON(w, r, status)
			return
		}
		status.GitOpsPhase = gitopsStatus.Phase
		status.Message = gitopsStatus.Message

		switch gitopsStatus.Phase {
		case "Failed":
			status.Phase = "failed"
			render.JSON(w, r, status)
			return
		case "Ready":
			// fall through to the deployment/reachability checks below
		default:
			status.Phase = "syncing"
			render.JSON(w, r, status)
			return
		}
	}

	if background {
		backgroundDeployPhase(app, &status)
		render.JSON(w, r, status)
		return
	}

	if app.Health != models.HealthHealthy || app.Replicas.Ready < app.Replicas.Desired {
		status.Phase = "starting"
		status.Message = "waiting for pods to become ready"
		render.JSON(w, r, status)
		return
	}

	status.Phase = "verifying"
	if domain != "" {
		reqCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://"+domain, nil)
		if err == nil {
			resp, err := deployReachabilityClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				status.Reachable = resp.StatusCode < 500
			}
		}
	}

	if status.Reachable {
		status.Phase = "ready"
		status.Message = "deployed and reachable"
	} else {
		status.Message = "app is running but not reachable at its domain yet"
	}

	render.JSON(w, r, status)
}

func (h *AppHandler) GetPods(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"pods": []string{}})
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	pods, err := h.k8sService.GetPods(r.Context(), app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	if err != nil {
		h.handleError(w, r, err, "Failed to get pods")
		return
	}
	render.JSON(w, r, map[string]interface{}{"pods": pods})
}

func (h *AppHandler) GetEvents(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"events": []string{}})
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	events, err := h.k8sService.GetEvents(r.Context(), app.CloudSpaceID, app.TenantCRName, app.Namespace)
	if err != nil {
		h.handleError(w, r, err, "Failed to get events")
		return
	}
	render.JSON(w, r, map[string]interface{}{"events": events})
}

func (h *AppHandler) GetLogs(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"logs": []string{}})
		return
	}

	podName := r.URL.Query().Get("pod")
	container := r.URL.Query().Get("container")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	follow := r.URL.Query().Get("follow") == "true"

	if podName == "" {
		h.sendError(w, r, "pod query parameter is required", http.StatusBadRequest)
		return
	}

	opts := ports.LogOptions{
		Tail:      tail,
		Follow:    follow,
		Container: container,
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	logs, err := h.k8sService.GetLogs(r.Context(), app.CloudSpaceID, app.TenantCRName, app.Namespace, podName, opts)
	if err != nil {
		h.handleError(w, r, err, "Failed to get logs")
		return
	}
	render.JSON(w, r, map[string]interface{}{"logs": logs, "app_id": appID})
}

func (h *AppHandler) GetConfig(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}
	render.JSON(w, r, map[string]interface{}{"config": app.Configuration})
}

func (h *AppHandler) UpdateConfig(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")

	var config models.Configuration
	if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	app.Configuration = config
	if err := h.appService.UpdateApp(r.Context(), app, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to update config")
		return
	}

	render.JSON(w, r, dto.SuccessResponse{Message: "Config updated"})
}

// UpdateWorkload replaces a background service's run settings (schedule,
// pause, command, limits). The change goes through the CR, so git, like
// every other config change: pausing a schedule on the live CronJob would
// be reverted by Flux.
func (h *AppHandler) UpdateWorkload(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")

	var workload models.Workload
	if err := json.NewDecoder(r.Body).Decode(&workload); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}
	if app.EffectiveKind() == models.AppKindWeb {
		h.sendError(w, r, "Web apps have no workload settings", http.StatusBadRequest)
		return
	}

	if err := keepManagedQueue(app.Workload, &workload); err != nil {
		h.handleError(w, r, err, "Invalid workload")
		return
	}
	services.InheritImageSource(app.Workload, &workload)
	prepared, err := services.PrepareWorkload(app.EffectiveKind(), &workload)
	if err != nil {
		h.handleError(w, r, err, "Invalid workload")
		return
	}
	if err := h.appService.ApplyImageSource(r.Context(), app, prepared, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Invalid image source")
		return
	}
	if err := h.appService.UpdateApp(r.Context(), app, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to update workload")
		return
	}

	render.JSON(w, r, map[string]interface{}{"workload": app.Workload})
}

// keepManagedQueue refuses to move a queue worker off the managed queue it was
// created with, because its connection variable belongs to that queue.
func keepManagedQueue(previous, next *models.Workload) error {
	if previous == nil || previous.Queue == nil || previous.Queue.ManagedQueueID == "" {
		if next.Queue != nil && next.Queue.ManagedQueueID != "" {
			return pkgerrors.NewValidationError("a queue worker can only be given a managed queue when it's created")
		}
		return nil
	}
	if next.Queue == nil || (next.Queue.ManagedQueueID != "" && next.Queue.ManagedQueueID != previous.Queue.ManagedQueueID) {
		return pkgerrors.NewValidationError("a queue worker can't change which managed queue it uses")
	}
	next.Queue.ManagedQueueID = previous.Queue.ManagedQueueID
	return nil
}

func (h *AppHandler) GetEnvVars(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}
	render.JSON(w, r, map[string]interface{}{"env_vars": app.Configuration.EnvVars})
}

func (h *AppHandler) UpdateEnvVars(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")

	var envVars []models.EnvVar
	if err := json.NewDecoder(r.Body).Decode(&envVars); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}

	app.Configuration.EnvVars = envVars
	if err := h.appService.UpdateApp(r.Context(), app, middleware.GetTenantID(r.Context())); err != nil {
		h.handleError(w, r, err, "Failed to update env vars")
		return
	}

	render.JSON(w, r, dto.SuccessResponse{Message: "Env vars updated"})
}

func (h *AppHandler) sendError(w http.ResponseWriter, r *http.Request, message string, code int) {
	w.WriteHeader(code)
	render.JSON(w, r, dto.ErrorResponse{
		Error:   http.StatusText(code),
		Message: message,
		Code:    code,
	})
}

func (h *AppHandler) handleError(w http.ResponseWriter, r *http.Request, err error, fallback string) {
	if appErr, ok := err.(*pkgerrors.AppError); ok {
		switch appErr.Code {
		case "NOT_FOUND":
			h.sendError(w, r, fallback, http.StatusNotFound)
			return
		case "VALIDATION_ERROR":
			h.sendError(w, r, appErr.Message, http.StatusBadRequest)
			return
		case "CONFLICT":
			h.sendError(w, r, appErr.Message, http.StatusConflict)
			return
		default:
			h.sendError(w, r, fallback, http.StatusInternalServerError)
			return
		}
	}

	h.logger.Error("handler error", zap.Error(err))
	h.sendError(w, r, fallback, http.StatusInternalServerError)
}
