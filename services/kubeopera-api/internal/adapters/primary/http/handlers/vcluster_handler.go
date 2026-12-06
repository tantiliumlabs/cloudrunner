package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// vclusterAppCascadeLimit bounds the FindAll page size used to cascade-
// delete an app's records when its vCluster is deleted. Generous for this
// platform's actual scale; a tenant with more apps than this in one
// vCluster would need this raised.
const vclusterAppCascadeLimit = 1000

// tenantSystemNamespace mirrors tenant-controller's kube.systemNamespace --
// the namespace tenant-controller stores each tenant's kubeconfig Secret
// in. Not a shared constant between the two services today; keep in sync
// manually if that ever changes.
const tenantSystemNamespace = "kubeopera-system"

// VClusterHandler provisions vClusters (Tenant CRs) scoped to a CloudSpace.
// Provisioning is an explicit, user-initiated action — never auto-triggered
// by app deployment.
type VClusterHandler struct {
	crClient       *kubernetesadapter.CRClient
	clientset      *kubernetes.Clientset   // reads the kubeconfig Secret directly; see Kubeconfig
	k8sService     ports.KubernetesService // Pods/Events -- vCluster-wide, see ListVClusterPods/ListVClusterEvents
	appRepo        ports.AppRepository     // cascade-deletes an app's DB row + CR when its vCluster is deleted, see Delete
	authServiceURL string
	httpClient     *http.Client
	logger         *zap.Logger
	sizing         VClusterSizing
}

func NewVClusterHandler(crClient *kubernetesadapter.CRClient, clientset *kubernetes.Clientset, k8sService ports.KubernetesService, appRepo ports.AppRepository, authServiceURL string, logger *zap.Logger) *VClusterHandler {
	return &VClusterHandler{
		crClient:       crClient,
		clientset:      clientset,
		k8sService:     k8sService,
		appRepo:        appRepo,
		authServiceURL: strings.TrimRight(authServiceURL, "/"),
		httpClient:     &http.Client{Timeout: 15 * time.Second},
		logger:         logger,
		sizing:         DefaultVClusterSizing,
	}
}

// WithSizing sets the control-plane size and system reserve new environments
// get (VCLUSTER_CP_*, VCLUSTER_SYSTEM_*).
func (h *VClusterHandler) WithSizing(s VClusterSizing) *VClusterHandler {
	h.sizing = s
	return h
}

type provisionVClusterRequest struct {
	Name string `json:"name"`
	// CPU and Memory size the vCluster's control plane; blank uses the
	// configured default.
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	// AppCPU and AppMemory cap what the environment's apps may request in
	// total. Both or neither; neither means no cap.
	AppCPU    string `json:"app_cpu,omitempty"`
	AppMemory string `json:"app_memory,omitempty"`
}

type resizeVClusterRequest struct {
	AppCPU    string `json:"app_cpu"`
	AppMemory string `json:"app_memory"`
}

// Create godoc
// @Summary Provision a vCluster within a CloudSpace
// @Description Creates a Tenant CR; tenant-controller asynchronously reconciles it into a real vCluster
// @Tags VClusters
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param request body provisionVClusterRequest true "vCluster provisioning request"
// @Success 201 {object} kubernetesadapter.TenantSummary
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/vclusters [post]
func (h *VClusterHandler) Create(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	status, quota, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID)
	if err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	var req provisionVClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if req.CPU == "" {
		req.CPU = h.sizing.ControlPlane.CPU
	}
	if req.Memory == "" {
		req.Memory = h.sizing.ControlPlane.Memory
	}
	sizing := kubernetesadapter.TenantSizing{ControlPlane: kubernetesadapter.TenantQuota{CPU: req.CPU, Memory: req.Memory}}
	if req.AppCPU != "" || req.AppMemory != "" {
		app, err := parseAppQuota(req.AppCPU, req.AppMemory)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		system := h.sizing.SystemReserve
		sizing.AppQuota, sizing.SystemReserve = app, &system
	}
	want, err := environmentFootprint(&sizing.ControlPlane, sizing.AppQuota, sizing.SystemReserve)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// A CloudSpace with a non-zero CPU/Memory caps all its environments
	// together; 0 (the default) means unbounded.
	if quota != nil && (quota.CPU > 0 || quota.Memory > 0) {
		existing, err := h.crClient.ListTenantsByCloudSpace(r.Context(), cloudSpaceID)
		if err != nil {
			h.logger.Error("failed to list tenants for quota check", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
			http.Error(w, "failed to check the cloudspace's quota", http.StatusInternalServerError)
			return
		}
		if err := checkCloudSpaceCapacity(quota, existing, "", want); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	summary, err := h.crClient.CreateSizedTenant(r.Context(), userID, req.Name, cloudSpaceID, sizing)
	if err != nil {
		h.logger.Error("failed to create Tenant CR", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to provision vCluster", http.StatusInternalServerError)
		return
	}

	render.Status(r, http.StatusCreated)
	render.JSON(w, r, summary)
}

// Resize godoc
// @Summary Change how much CPU and memory an environment's apps may request
// @Description Sets the environment's app quota. It must fit in what the cloudspace's quota leaves after its other environments. Lowering it below current use stops new pods starting until usage drops; running pods keep running.
// @Tags VClusters
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param name path string true "Tenant CR name"
// @Param request body resizeVClusterRequest true "New app quota"
// @Success 200 {object} kubernetesadapter.TenantSummary
// @Failure 400 {object} ErrorResponse "Invalid size, or more than the cloudspace has left"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Failure 404 {object} ErrorResponse "No such environment in this CloudSpace"
// @Router /cloudspaces/{cloudSpaceId}/vclusters/{name} [patch]
func (h *VClusterHandler) Resize(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	name := chi.URLParam(r, "name")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	status, quota, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID)
	if err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	var req resizeVClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	app, err := parseAppQuota(req.AppCPU, req.AppMemory)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	current, err := h.crClient.GetTenant(r.Context(), cloudSpaceID, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "environment not found", http.StatusNotFound)
			return
		}
		h.logger.Error("failed to get tenant", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to read the environment", http.StatusInternalServerError)
		return
	}
	system := h.sizing.SystemReserve
	if current.SystemReserve != nil {
		system = *current.SystemReserve
	}
	controlPlane := current.ControlPlane
	if controlPlane == nil {
		controlPlane = &h.sizing.ControlPlane
	}
	want, err := environmentFootprint(controlPlane, app, &system)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if quota != nil && (quota.CPU > 0 || quota.Memory > 0) {
		existing, err := h.crClient.ListTenantsByCloudSpace(r.Context(), cloudSpaceID)
		if err != nil {
			h.logger.Error("failed to list tenants for quota check", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
			http.Error(w, "failed to check the cloudspace's quota", http.StatusInternalServerError)
			return
		}
		if err := checkCloudSpaceCapacity(quota, existing, name, want); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	summary, err := h.crClient.SetAppQuota(r.Context(), cloudSpaceID, name, *app, system)
	if err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "environment not found", http.StatusNotFound)
			return
		}
		h.logger.Error("failed to resize tenant", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to resize the environment", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, summary)
}

// List godoc
// @Summary List vClusters provisioned for a CloudSpace
// @Description Returns each Tenant CR's reconciliation status (Pending/Provisioning/Ready/Failed) for polling
// @Tags VClusters
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Success 200 {array} kubernetesadapter.TenantSummary
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/vclusters [get]
func (h *VClusterHandler) List(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	summaries, err := h.crClient.ListTenantsByCloudSpace(r.Context(), cloudSpaceID)
	if err != nil {
		h.logger.Error("failed to list tenants", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list vclusters", http.StatusInternalServerError)
		return
	}

	render.JSON(w, r, summaries)
}

// Get godoc
// @Summary Get a single vCluster's status/detail
// @Tags VClusters
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param name path string true "Tenant/vCluster name"
// @Success 200 {object} kubernetesadapter.TenantSummary
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Failure 404 {object} ErrorResponse "vCluster not found"
// @Router /cloudspaces/{cloudSpaceId}/vclusters/{name} [get]
func (h *VClusterHandler) Get(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	name := chi.URLParam(r, "name")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	summary, err := h.crClient.GetTenant(r.Context(), cloudSpaceID, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "vcluster not found", http.StatusNotFound)
			return
		}
		h.logger.Error("failed to get tenant", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID), zap.String("name", name))
		http.Error(w, "failed to get vcluster", http.StatusInternalServerError)
		return
	}

	render.JSON(w, r, summary)
}

// Pods godoc
// @Summary List every pod across a CloudSpace's vCluster
// @Description Spans all of the tenant's app namespaces inside their vCluster (not one app at a time) -- backs the tenant dashboard's Workloads/Home/Performance views.
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/pods [get]
func (h *VClusterHandler) Pods(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"pods": []string{}})
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	pods, err := h.k8sService.ListVClusterPods(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster pods", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list pods", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"pods": pods})
}

// Events godoc
// @Summary List every event across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/events [get]
func (h *VClusterHandler) Events(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"events": []string{}})
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	events, err := h.k8sService.ListVClusterEvents(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster events", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list events", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"events": events})
}

// Deployments/Services/Ingresses/PVCs/Jobs/CronJobs mirror Pods/Events
// exactly (same auth, same ?vcluster= disambiguation) -- one per resource
// type the Kubernetes Workloads tab's sub-tabs need tenant-scoped listing
// for.

// Deployments godoc
// @Summary List every Deployment across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/deployments [get]
func (h *VClusterHandler) Deployments(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"deployments": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	deployments, err := h.k8sService.ListVClusterDeployments(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster deployments", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list deployments", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"deployments": deployments})
}

// Services godoc
// @Summary List every Service across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/services [get]
func (h *VClusterHandler) Services(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"services": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	services, err := h.k8sService.ListVClusterServices(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster services", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list services", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"services": services})
}

// Ingresses godoc
// @Summary List every Ingress across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/ingresses [get]
func (h *VClusterHandler) Ingresses(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"ingresses": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	ingresses, err := h.k8sService.ListVClusterIngresses(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster ingresses", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list ingresses", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"ingresses": ingresses})
}

// PVCs godoc
// @Summary List every PersistentVolumeClaim across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/pvcs [get]
func (h *VClusterHandler) PVCs(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"pvcs": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	pvcs, err := h.k8sService.ListVClusterPVCs(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster pvcs", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list pvcs", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"pvcs": pvcs})
}

// Jobs godoc
// @Summary List every Job across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/jobs [get]
func (h *VClusterHandler) Jobs(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"jobs": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	jobs, err := h.k8sService.ListVClusterJobs(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster jobs", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list jobs", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"jobs": jobs})
}

// CronJobs godoc
// @Summary List every CronJob across a CloudSpace's vCluster
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/cronjobs [get]
func (h *VClusterHandler) CronJobs(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"cronjobs": []string{}})
		return
	}
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}
	cronjobs, err := h.k8sService.ListVClusterCronJobs(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"))
	if err != nil {
		h.logger.Error("failed to list vcluster cronjobs", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		http.Error(w, "failed to list cronjobs", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"cronjobs": cronjobs})
}

// Logs godoc
// @Summary Fetch a pod's logs from a CloudSpace's vCluster
// @Description Namespace-agnostic-caller variant of AppHandler.GetLogs -- for the generic Kubernetes Workloads browser, which lists pods across a whole vCluster (Pods above) and has no single app in context to route through the app-scoped endpoint.
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param podName path string true "Pod name"
// @Param namespace query string true "Namespace the pod lives in"
// @Param vcluster query string false "Tenant CR name, when the CloudSpace owns more than one vCluster"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Router /cloudspaces/{cloudSpaceId}/logs/{podName} [get]
func (h *VClusterHandler) Logs(w http.ResponseWriter, r *http.Request) {
	if h.k8sService == nil {
		render.JSON(w, r, map[string]interface{}{"logs": []string{}})
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	podName := chi.URLParam(r, "podName")
	namespace := r.URL.Query().Get("namespace")
	if namespace == "" {
		http.Error(w, "namespace query parameter is required", http.StatusBadRequest)
		return
	}
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	opts := ports.LogOptions{
		Tail:      tail,
		Container: r.URL.Query().Get("container"),
		Follow:    r.URL.Query().Get("follow") == "true",
	}

	logs, err := h.k8sService.GetLogs(r.Context(), cloudSpaceID, r.URL.Query().Get("vcluster"), namespace, podName, opts)
	if err != nil {
		h.logger.Error("failed to get pod logs", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID), zap.String("pod", podName))
		http.Error(w, "failed to get logs", http.StatusInternalServerError)
		return
	}
	render.JSON(w, r, map[string]interface{}{"logs": logs})
}

// Delete godoc
// @Summary Delete a vCluster
// @Description Deletes the Tenant CR, triggering tenant-controller's finalizer-driven cleanup (Helm uninstall, namespace teardown). Asynchronous -- poll List/Get until the vCluster is gone.
// @Tags VClusters
// @Security BearerAuth
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param name path string true "Tenant/vCluster name"
// @Success 202 "Deletion started"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Failure 404 {object} ErrorResponse "vCluster not found"
// @Router /cloudspaces/{cloudSpaceId}/vclusters/{name} [delete]
func (h *VClusterHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	name := chi.URLParam(r, "name")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	if err := h.crClient.DeleteTenant(r.Context(), cloudSpaceID, name); err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "vcluster not found", http.StatusNotFound)
			return
		}
		h.logger.Error("failed to delete tenant", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID), zap.String("name", name))
		http.Error(w, "failed to delete vcluster", http.StatusInternalServerError)
		return
	}

	// Cascade to this vCluster's own apps -- confirmed live: without this,
	// deleting a vCluster left every app that lived in it permanently
	// orphaned in Postgres (nothing left to sync status from, forever),
	// with no way to clean them up except this same vCluster-delete
	// action. Best-effort: the vCluster is already gone at this point
	// regardless of how this cleanup goes, so a partial failure here
	// shouldn't fail the overall (already-succeeded) delete request.
	if h.appRepo != nil {
		apps, _, err := h.appRepo.FindAll(r.Context(), ports.AppFilter{
			CloudSpaceID: cloudSpaceID,
			TenantCRName: name,
			PerPage:      vclusterAppCascadeLimit,
		})
		if err != nil {
			h.logger.Warn("failed to list apps for vcluster-delete cascade", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID), zap.String("name", name))
		}
		for _, app := range apps {
			if h.crClient != nil {
				if err := h.crClient.DeleteKubeOperaApp(r.Context(), app.Name, app.Namespace, app.ID); err != nil {
					h.logger.Warn("failed to delete app CR during vcluster-delete cascade", zap.Error(err), zap.String("app", app.ID))
				}
			}
			if err := h.appRepo.Delete(r.Context(), app.ID, ""); err != nil {
				h.logger.Warn("failed to delete app record during vcluster-delete cascade", zap.Error(err), zap.String("app", app.ID))
			}
		}
	}

	// 202, not 200/204: the CR isn't actually gone yet -- tenant-controller's
	// finalizer-driven cleanup (Helm uninstall, namespace teardown) is still
	// in flight when this returns. Callers should keep polling List/Get.
	w.WriteHeader(http.StatusAccepted)
}

// Kubeconfig godoc
// @Summary Download a vCluster's kubeconfig
// @Description Returns the raw kubeconfig YAML tenant-controller extracted after provisioning. NOTE: today this kubeconfig's server field points at the vCluster's in-cluster Service DNS name -- it works from inside the platform's own cluster but not yet from an external kubectl. Public ingress routing is tracked separately.
// @Tags VClusters
// @Security BearerAuth
// @Produce application/yaml
// @Param cloudSpaceId path string true "CloudSpace ID"
// @Param name path string true "Tenant/vCluster name"
// @Success 200 {string} string "kubeconfig YAML"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Failure 404 {object} ErrorResponse "vCluster or kubeconfig not found"
// @Router /cloudspaces/{cloudSpaceId}/vclusters/{name}/kubeconfig [get]
func (h *VClusterHandler) Kubeconfig(w http.ResponseWriter, r *http.Request) {
	if h.crClient == nil || h.clientset == nil {
		http.Error(w, "vCluster provisioning is not available", http.StatusServiceUnavailable)
		return
	}

	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	name := chi.URLParam(r, "name")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	if status, _, err := h.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.respondUpstreamError(w, status, err)
		return
	}

	// Confirm name actually belongs to cloudSpaceID before serving any
	// secret contents -- same ownership check as Get/Delete.
	if _, err := h.crClient.GetTenant(r.Context(), cloudSpaceID, name); err != nil {
		http.Error(w, "vcluster not found", http.StatusNotFound)
		return
	}

	secretName := fmt.Sprintf("tenant-%s-kubeconfig", cloudSpaceID)
	secret, err := h.clientset.CoreV1().Secrets(tenantSystemNamespace).Get(r.Context(), secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "kubeconfig not available yet", http.StatusNotFound)
			return
		}
		// Forbidden (RBAC gap) or any other API-server error must not be
		// reported as "not available yet" -- confirmed live: a missing
		// secrets:get permission surfaced this way and looked identical to
		// a real "still provisioning" state, with nothing in the response
		// to tell them apart.
		h.logger.Error("failed to read kubeconfig secret", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID), zap.String("name", name))
		http.Error(w, "failed to retrieve kubeconfig", http.StatusInternalServerError)
		return
	}
	kubeconfig := secret.Data["kubeconfig"]
	if len(kubeconfig) == 0 {
		http.Error(w, "kubeconfig not available yet", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-kubeconfig.yaml"`, name))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(kubeconfig)
}

// cloudSpaceQuota is the subset of auth-service's CloudSpace fields Create
// needs to enforce quota bounds. CPU is whole cores, Memory is MiB -- both
// 0 means "unset" (no bound from this CloudSpace).
type cloudSpaceQuota struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
}

// verifyCloudSpaceOwnership forwards the caller's bearer token to auth-service's
// self-service GET /cloudspaces/{id} — a non-2xx there (403 not-owner/not-member,
// 404 not-found) means the caller may not operate on this CloudSpace.
// Returns the upstream status code (0 if the request itself failed) and the
// CloudSpace's own CPU/Memory quota (nil if the request failed).
func (h *VClusterHandler) verifyCloudSpaceOwnership(authHeader, cloudSpaceID string) (int, *cloudSpaceQuota, error) {
	req, err := http.NewRequest(http.MethodGet,
		fmt.Sprintf("%s/api/v1/cloudspaces/%s", h.authServiceURL, cloudSpaceID), nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return resp.StatusCode, nil, fmt.Errorf("auth-service returned %d", resp.StatusCode)
	}

	var body struct {
		Data cloudSpaceQuota `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("decoding auth-service response: %w", err)
	}
	return resp.StatusCode, &body.Data, nil
}

func (h *VClusterHandler) respondUpstreamError(w http.ResponseWriter, upstreamStatus int, err error) {
	if upstreamStatus == 0 {
		h.logger.Error("failed to reach auth-service for cloudspace ownership check", zap.Error(err))
		http.Error(w, "failed to verify cloudspace ownership", http.StatusBadGateway)
		return
	}
	http.Error(w, "forbidden or cloudspace not found", upstreamStatus)
}
