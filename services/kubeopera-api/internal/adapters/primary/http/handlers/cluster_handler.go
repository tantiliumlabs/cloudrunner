package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"
	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	k8sadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

// ClusterHandler is host-infrastructure management, not app-facing data --
// every route on it is super_admin-only, matching how the frontend's own
// /clusters route is already gated (RequireRole role="super_admin"). That
// frontend gate is enforced here too rather than only trusted client-side.
type ClusterHandler struct {
	repo ports.ClusterRepository
	// selfInspector is nil when no in-cluster Kubernetes client is
	// configured for this deployment (e.g. local dev without a cluster) --
	// RegisterSelf degrades to a clear 503 rather than a nil-pointer panic.
	selfInspector *k8sadapter.SelfInspector
	// crClient is nil under the same conditions AppControllerEnabled/
	// vCluster provisioning already degrade under (see main.go) -- Create/
	// sync-on-read degrade to a clear 503/no-op rather than a nil-pointer
	// panic, matching selfInspector's own convention.
	crClient *k8sadapter.CRClient
	cfg      *config.Config
	logger   *zap.Logger
	// onChanged runs after the registry changes (host registered, cluster
	// connected or removed) -- workflow-manager re-reads it right away
	// instead of on its next periodic refresh. Nil-safe.
	onChanged func()
}

// OnClustersChanged sets the hook run after any registry change.
func (h *ClusterHandler) OnClustersChanged(fn func()) { h.onChanged = fn }

func (h *ClusterHandler) clustersChanged() {
	if h.onChanged != nil {
		go h.onChanged()
	}
}

func NewClusterHandler(repo ports.ClusterRepository, selfInspector *k8sadapter.SelfInspector, crClient *k8sadapter.CRClient, cfg *config.Config, logger *zap.Logger) *ClusterHandler {
	return &ClusterHandler{repo: repo, selfInspector: selfInspector, crClient: crClient, cfg: cfg, logger: logger}
}

func (h *ClusterHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.requireSuperAdmin(w, r) {
		return
	}
	clusters, err := h.repo.FindAll(r.Context())
	if err != nil {
		h.logger.Error("list clusters failed", zap.Error(err))
		h.sendError(w, r, "Failed to list clusters", http.StatusInternalServerError)
		return
	}
	if clusters == nil {
		// Encode an empty list as [] rather than null: the dashboard treats
		// "clusters" as an array and crashed when none were registered.
		clusters = []*models.Cluster{}
	}
	for _, c := range clusters {
		h.syncFromCR(r.Context(), c)
	}
	render.JSON(w, r, map[string]interface{}{"clusters": clusters})
}

func (h *ClusterHandler) Get(w http.ResponseWriter, r *http.Request) {
	if !h.requireSuperAdmin(w, r) {
		return
	}
	id := chi.URLParam(r, "clusterId")
	cluster, err := h.repo.FindByID(r.Context(), id)
	if err != nil {
		h.sendError(w, r, "Cluster not found", http.StatusNotFound)
		return
	}
	h.syncFromCR(r.Context(), cluster)
	render.JSON(w, r, map[string]interface{}{"cluster": cluster})
}

// syncFromCR keeps a connected/provisioned cluster's status/message columns
// in sync with its HostCluster CR -- sync-on-read (called from List/Get),
// the same pattern AppService.getAppSynced already established for apps
// (see kubeopera-api's own app_service.go), rather than a new background
// poller. Self-registered clusters have no CR at all and are skipped;
// clusters already in a terminal state (ready/failed) are also skipped --
// the CR won't move again on its own past those (Ready is a controller
// no-op, Failed needs a manual re-trigger), so there's nothing to sync.
// Best-effort: a failed CR read/DB update just leaves the row's
// last-known status in place rather than failing the whole List/Get.
func (h *ClusterHandler) syncFromCR(ctx context.Context, c *models.Cluster) {
	if h.crClient == nil || c.Source == models.ClusterSourceSelfRegistered {
		return
	}
	if c.Status == models.ClusterStatusReady || c.Status == models.ClusterStatusFailed {
		return
	}
	summary, err := h.crClient.GetHostCluster(ctx, c.ID)
	if err != nil {
		return
	}
	newStatus := strings.ToLower(summary.Phase)
	if newStatus == "" || (newStatus == c.Status && summary.Message == c.Message) {
		return
	}
	if err := h.repo.UpdateStatus(ctx, c.ID, newStatus, summary.Message); err != nil {
		h.logger.Warn("sync cluster status from CR failed", zap.Error(err), zap.String("cluster_id", c.ID))
		return
	}
	c.Status = newStatus
	c.Message = summary.Message
}

// Delete removes a cluster's own row and, for a connected/provisioned
// cluster (never a self-registered one, which has no CR at all), issues
// deletion of its HostCluster CR too -- confirmed live: without this, the
// DB row disappeared but the CR was left behind forever, orphaned with its
// finalizer still attached, never disconnecting the target. The CR's own
// finalizer-driven cleanup (removing the GitRepository/Kustomization CRs
// and the stored kubeconfig Secret) is asynchronous and best-effort here,
// matching VClusterHandler.Delete's own established shape for Tenant CRs:
// issue the delete, don't block the API response on it finishing.
func (h *ClusterHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !h.requireSuperAdmin(w, r) {
		return
	}
	id := chi.URLParam(r, "clusterId")

	cluster, err := h.repo.FindByID(r.Context(), id)
	if err == nil && cluster.Source != models.ClusterSourceSelfRegistered && h.crClient != nil {
		if err := h.crClient.DeleteHostCluster(r.Context(), id); err != nil {
			h.logger.Warn("delete host cluster CR failed, continuing to remove the row", zap.Error(err), zap.String("cluster_id", id))
		}
	}

	if err := h.repo.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete cluster failed", zap.Error(err))
		h.sendError(w, r, "Failed to delete cluster", http.StatusInternalServerError)
		return
	}
	h.clustersChanged()
	render.JSON(w, r, dto.SuccessResponse{Message: "Cluster removed"})
}

// RegisterSelf registers the cluster kubeopera-api is already running in as
// the host cluster -- no kubeconfig or cloud credential is ever needed,
// since everything is derived from this pod's own in-cluster ServiceAccount
// identity. Idempotent: a repeat call returns the existing row (by its
// stable kube-system-namespace-UID fingerprint) rather than erroring or
// creating a duplicate, so re-clicking "Register this cluster" is always
// safe.
func (h *ClusterHandler) RegisterSelf(w http.ResponseWriter, r *http.Request) {
	if !h.requireSuperAdmin(w, r) {
		return
	}
	if h.selfInspector == nil {
		h.sendError(w, r, "Kubernetes access is not configured for this deployment -- cannot inspect the cluster it's running in", http.StatusServiceUnavailable)
		return
	}

	inspection, err := h.selfInspector.Inspect(r.Context())
	if err != nil {
		h.logger.Error("self-inspection failed", zap.Error(err))
		h.sendError(w, r, "Failed to inspect the cluster kubeopera is running in", http.StatusInternalServerError)
		return
	}

	existing, err := h.repo.FindByClusterUID(r.Context(), inspection.ClusterUID)
	if err != nil {
		h.logger.Error("lookup existing cluster failed", zap.Error(err))
		h.sendError(w, r, "Failed to check for an existing registration", http.StatusInternalServerError)
		return
	}
	if existing != nil {
		h.clustersChanged()
		render.JSON(w, r, map[string]interface{}{"cluster": existing})
		return
	}

	cluster := &models.Cluster{
		Name:              "Host Cluster",
		Provider:          inspection.Provider,
		Region:            inspection.Region,
		Source:            models.ClusterSourceSelfRegistered,
		IsHost:            true,
		Status:            models.ClusterStatusReady,
		KubernetesVersion: inspection.KubernetesVersion,
		NodeCount:         inspection.NodeCount,
		ReadyNodeCount:    inspection.ReadyNodeCount,
		ClusterUID:        inspection.ClusterUID,
		CreatedBy:         middleware.GetUserID(r.Context()),
		// The host the platform registers itself on is TKS: environments
		// with no placement get their vClusters here.
		IsTKS:   true,
		Purpose: models.ClusterPurposePlatform,
	}
	if err := h.repo.Create(r.Context(), cluster); err != nil {
		h.logger.Error("create cluster failed", zap.Error(err))
		// The partial unique index on is_host is the real backstop here --
		// a concurrent registration racing this one loses at the DB layer,
		// not silently creating a second host-cluster row.
		h.sendError(w, r, "Failed to register cluster -- a host cluster may already be registered", http.StatusConflict)
		return
	}

	h.clustersChanged()
	render.Status(r, http.StatusCreated)
	render.JSON(w, r, map[string]interface{}{"cluster": cluster})
}

// ── Tier 1: connect an existing cluster ────────────────────────────────────

type createClusterRequest struct {
	Name          string `json:"name"`
	Mode          string `json:"mode"`
	Provider      string `json:"provider"`
	Region        string `json:"region"`
	Kubeconfig    string `json:"kubeconfig,omitempty"`
	GitOpsRepoURL string `json:"git_ops_repo_url,omitempty"`
	GitOpsPath    string `json:"git_ops_path,omitempty"`
	// GitCredential is a Git PAT/token for GitOpsRepoURL -- required
	// together with it when GitOpsRepoURL is set (Phase 17, Stage 4: a
	// genuinely self-hosting customer's own repo). Omit both to use the
	// platform's own default gitops-iac repo + credentials, unchanged.
	GitCredential string `json:"git_credential,omitempty"`

	// Domain is the customer's own DNS zone for this environment --
	// required for every mode now that GeneratingGitOpsTree (Phase 17,
	// Stage 4) generates a real, customer-specific tree for every
	// HostCluster, not just freshly-provisioned ones.
	Domain string `json:"domain"`
	// RegistryUsername/RegistryPassword: a customer-supplied container-
	// registry pull credential, used instead of the platform's own
	// default (Phase 17, Stage 4's confirmed decision). Both empty is
	// valid -- falls back to the platform default.
	RegistryUsername string `json:"registry_username,omitempty"`
	RegistryPassword string `json:"registry_password,omitempty"`

	// AdminEmail/AdminUsername: when both set, host-cluster-controller
	// creates a super-admin account automatically once this environment's
	// apps have reconciled (Phase 17, Stage 3) -- the generated password
	// is retrievable afterward from the Secret status.admin_password_secret
	// names. Both empty means no account is created and the resulting
	// install has no way to log in yet -- a deliberate choice, never
	// silently defaulted to a known identity/password (the exact problem
	// the old hardcoded migration seed had).
	AdminEmail    string `json:"admin_email,omitempty"`
	AdminUsername string `json:"admin_username,omitempty"`

	// Tier 2 (mode=provision_vanilla/provision_eks) only.
	NodeCount         int    `json:"node_count,omitempty"`
	InstanceType      string `json:"instance_type,omitempty"`
	KubernetesVersion string `json:"kubernetes_version,omitempty"`
	// ControlPlaneCount is vanilla_kubeadm-only (EKS manages its own
	// control plane). Omitted/0 defaults to 1 (single control-plane, the
	// existing behavior) all the way down through cluster-provisioner's
	// own RenderTerraformEnvironment.
	ControlPlaneCount int `json:"control_plane_count,omitempty"`
	// CredentialID references a row in auth-service's cloud_credentials
	// store (see auth-service's admin/cloud-credentials endpoints) -- this
	// handler never sees the underlying secret material, only this
	// opaque ID, which cluster-provisioner resolves itself immediately
	// before starting the Terraform Job.
	CredentialID string `json:"credential_id,omitempty"`
}

var clusterNameSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Create handles POST /clusters. mode=connect_existing (Tier 1) and
// mode=provision_vanilla/provision_eks (Tier 2, fresh/managed cluster
// creation via cluster-provisioner) are both implemented.
func (h *ClusterHandler) Create(w http.ResponseWriter, r *http.Request) {
	if !h.requireSuperAdmin(w, r) {
		return
	}
	if h.crClient == nil {
		h.sendError(w, r, "GitOps/Kubernetes integration is not configured for this deployment", http.StatusServiceUnavailable)
		return
	}

	var req createClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "Invalid request body", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		h.sendError(w, r, "name is required", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Domain) == "" {
		h.sendError(w, r, "domain is required", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.GitOpsRepoURL) != "" && strings.TrimSpace(req.GitCredential) == "" {
		h.sendError(w, r, "git_credential is required when git_ops_repo_url is set", http.StatusBadRequest)
		return
	}

	var source string
	switch req.Mode {
	case "connect_existing":
		source = models.ClusterSourceConnectedExisting
		if strings.TrimSpace(req.Kubeconfig) == "" {
			h.sendError(w, r, "kubeconfig is required for mode=connect_existing", http.StatusBadRequest)
			return
		}
		// Confirm it at least parses as YAML before creating anything --
		// the real reachability check (does this kubeconfig actually
		// work) happens asynchronously in host-cluster-controller's
		// ValidatingAccess phase; this is just enough validation to
		// reject obviously-garbage input with a specific message instead
		// of a raw HTTP status, the confirmed UX gap in the original stub
		// ProvisionModal.
		var probe map[string]interface{}
		if err := yaml.Unmarshal([]byte(req.Kubeconfig), &probe); err != nil {
			h.sendError(w, r, fmt.Sprintf("kubeconfig is not valid YAML: %v", err), http.StatusBadRequest)
			return
		}
	case "provision_vanilla", "provision_eks":
		source = models.ClusterSourceProvisionedVanilla
		if req.Mode == "provision_eks" {
			source = models.ClusterSourceProvisionedEKS
		}
		if strings.TrimSpace(req.Region) == "" {
			h.sendError(w, r, "region is required for provisioning", http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.CredentialID) == "" {
			h.sendError(w, r, "credential_id is required for provisioning", http.StatusBadRequest)
			return
		}
	default:
		h.sendError(w, r, "mode must be connect_existing, provision_vanilla, or provision_eks", http.StatusBadRequest)
		return
	}

	provider := req.Provider
	if provider == "" {
		provider = "unknown"
		if req.Mode != "connect_existing" {
			provider = "aws" // only AWS has a real cluster-provisioner implementation as of Tier 2
		}
	}

	cluster := &models.Cluster{
		Name:      req.Name,
		Provider:  provider,
		Region:    req.Region,
		Source:    source,
		IsHost:    false,
		Status:    models.ClusterStatusPending,
		CreatedBy: middleware.GetUserID(r.Context()),
	}
	if err := h.repo.Create(r.Context(), cluster); err != nil {
		h.logger.Error("create cluster row failed", zap.Error(err))
		h.sendError(w, r, "Failed to create cluster", http.StatusInternalServerError)
		return
	}

	ctx := r.Context()
	if err := h.createHostClusterCR(ctx, cluster, req); err != nil {
		h.logger.Error("create host cluster CR failed", zap.Error(err), zap.String("cluster_id", cluster.ID))
		_ = h.repo.UpdateStatus(ctx, cluster.ID, models.ClusterStatusFailed, err.Error())
		h.sendError(w, r, fmt.Sprintf("Cluster record created, but connecting it failed: %v", err), http.StatusInternalServerError)
		return
	}

	h.clustersChanged()
	render.Status(r, http.StatusAccepted)
	render.JSON(w, r, map[string]interface{}{"cluster": cluster})
}

// createHostClusterCR provisions everything host-cluster-controller needs
// before creating the HostCluster CR itself. For connect_existing: the
// admin-supplied kubeconfig as a Secret it can read
// (EnsureConnectKubeconfigSecret). For provision_vanilla/provision_eks:
// nothing extra -- cluster-provisioner is the one that produces a
// kubeconfig, later, via host-cluster-controller's own Provisioning phase.
// Both modes share the GitOps credentials Secret (EnsureGitOpsCredentialsSecret)
// unless the caller explicitly named a different repo (in which case
// defaulting to this platform's own gitops-iac credentials would be
// actively wrong).
func (h *ClusterHandler) createHostClusterCR(ctx context.Context, cluster *models.Cluster, req createClusterRequest) error {
	var inputSecretName string
	if req.Mode == "connect_existing" {
		var err error
		inputSecretName, err = h.crClient.EnsureConnectKubeconfigSecret(ctx, cluster.ID, []byte(req.Kubeconfig))
		if err != nil {
			return fmt.Errorf("store supplied kubeconfig: %w", err)
		}
	}

	gitOpsRepoURL := req.GitOpsRepoURL
	usingDefaultRepo := gitOpsRepoURL == ""
	if usingDefaultRepo {
		gitOpsRepoURL = h.cfg.HostClusterGitOpsRepoURL
		if gitOpsRepoURL == "" {
			return fmt.Errorf("no GitOps repo: pass gitOpsRepoURL or set HOST_CLUSTER_GITOPS_REPO_URL")
		}
	}
	gitOpsPath := req.GitOpsPath
	if gitOpsPath == "" {
		gitOpsPath = "fluxcd/clusters/" + slugifyClusterName(cluster.Name)
	}

	var gitCredsSecretName string
	if usingDefaultRepo {
		var err error
		gitCredsSecretName, err = h.crClient.EnsureGitOpsCredentialsSecret(ctx)
		if err != nil {
			return fmt.Errorf("provision git credentials: %w", err)
		}
	} else {
		// A genuinely self-hosting customer's own repo + credential (Phase
		// 17, Stage 4) -- req.GitCredential's presence is already enforced
		// by Create's own validation whenever GitOpsRepoURL is set.
		var err error
		gitCredsSecretName, err = h.crClient.EnsureGitCredentialSecret(ctx, cluster.ID, req.GitCredential)
		if err != nil {
			return fmt.Errorf("provision caller-supplied git credential: %w", err)
		}
	}

	var registryPullSecretName string
	if strings.TrimSpace(req.RegistryUsername) != "" && strings.TrimSpace(req.RegistryPassword) != "" {
		var err error
		registryPullSecretName, err = h.crClient.EnsureRegistryPullSecret(ctx, cluster.ID, req.RegistryUsername, req.RegistryPassword)
		if err != nil {
			return fmt.Errorf("provision registry pull credential: %w", err)
		}
	}

	var provisioning *k8sadapter.ProvisioningSpec
	if req.Mode != "connect_existing" {
		topology := "vanilla_kubeadm"
		if req.Mode == "provision_eks" {
			topology = "eks"
		}
		provisioning = &k8sadapter.ProvisioningSpec{
			Topology:          topology,
			NodeCount:         req.NodeCount,
			InstanceType:      req.InstanceType,
			KubernetesVersion: req.KubernetesVersion,
			CredentialRef:     req.CredentialID,
			ControlPlaneCount: req.ControlPlaneCount,
			// cluster.ID is already a unique, DNS-1123-safe UUID -- reused
			// directly as the generated Terraform environment's own name
			// (environments/cluster-<id>/) rather than deriving a second
			// identifier from the (mutable, non-unique) cluster name.
			TerraformEnvironment: "cluster-" + cluster.ID,
		}
	}

	if _, err := h.crClient.CreateHostCluster(ctx, cluster.ID, req.Mode, cluster.Provider, cluster.Region, inputSecretName, gitOpsRepoURL, gitOpsPath, gitCredsSecretName, req.Domain, registryPullSecretName, req.AdminEmail, req.AdminUsername, provisioning); err != nil {
		return fmt.Errorf("create HostCluster CR: %w", err)
	}
	return nil
}

func slugifyClusterName(name string) string {
	slug := clusterNameSlugRe.ReplaceAllString(strings.ToLower(name), "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		return "cluster"
	}
	return slug
}

func (h *ClusterHandler) requireSuperAdmin(w http.ResponseWriter, r *http.Request) bool {
	if middleware.GetUserType(r.Context()) != "super_admin" {
		h.sendError(w, r, "Forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func (h *ClusterHandler) sendError(w http.ResponseWriter, r *http.Request, message string, code int) {
	w.WriteHeader(code)
	render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: message, Code: code})
}

// internalCluster is a cluster as service-to-service callers see it:
// including the kubeconfig Secret's name (never its content), which the
// public Cluster JSON deliberately omits.
type internalCluster struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Provider         string `json:"provider"`
	Region           string `json:"region"`
	IsHost           bool   `json:"is_host"`
	Status           string `json:"status"`
	KubeconfigSecret string `json:"kubeconfig_secret"`
	// ClusterUID is the kube-system namespace UID of a self-registered
	// cluster -- how workflow-manager recognises the host it runs in.
	ClusterUID string `json:"cluster_uid,omitempty"`
	// TenantID owns a workload cluster; IsTKS marks Tantilium's own host
	// clusters. nodes-manager needs both to scope capacity changes.
	TenantID string `json:"tenant_id,omitempty"`
	IsTKS    bool   `json:"is_tks"`
}

// ListInternal serves /internal/v1/clusters (InternalAPIKey) --
// workflow-manager's view of the cluster registry: which clusters to
// watch, and where their kubeconfigs live in this namespace.
func (h *ClusterHandler) ListInternal(w http.ResponseWriter, r *http.Request) {
	clusters, err := h.repo.FindAll(r.Context())
	if err != nil {
		h.logger.Error("list clusters failed", zap.Error(err))
		h.sendError(w, r, "Failed to list clusters", http.StatusInternalServerError)
		return
	}
	out := make([]internalCluster, 0, len(clusters))
	for _, c := range clusters {
		out = append(out, internalCluster{ID: c.ID, Name: c.Name, Provider: c.Provider, Region: c.Region,
			IsHost: c.IsHost, Status: c.Status, KubeconfigSecret: c.KubeconfigSecret, ClusterUID: c.ClusterUID,
			TenantID: c.TenantID, IsTKS: c.IsTKS})
	}
	render.JSON(w, r, map[string]interface{}{"clusters": out})
}
