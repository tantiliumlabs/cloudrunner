package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
	"github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/callback"
	"github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/flux"
	helmclient "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/helm"
	"github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/kube"
)

// gitCredentialsSecretName must match kubeopera-api's FLUX_GIT_SECRET_REF
// (default "fleet-git-credentials", see kubeopera-api/internal/infrastructure/
// config/config.go) -- that's the name app-controller's GitRepository CRs
// will reference, so the Secret provisioned here (inside each vCluster)
// and the one it reads on the host cluster must agree on this name.
const gitCredentialsSecretName = "fleet-git-credentials"

const (
	requeueReady = 0                // no requeue when done
	requeueFast  = 15 * time.Second // poll while Helm install is running
	requeueError = 30 * time.Second // back-off on transient errors

	// deleteStartedAtAnnotation records when reconcileDelete first started
	// tearing down a tenant, so a namespace stuck in Terminating (e.g. a
	// PVC with its own finalizer) can be given up on after a bounded time
	// instead of retrying forever.
	deleteStartedAtAnnotation = "kubeopera.io/delete-started-at"
	deleteGiveUpAfter         = 15 * time.Minute
)

// TenantReconciler provisions a vCluster for each Tenant CR and tracks its lifecycle.
type TenantReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	RestConfig *rest.Config
	helm       *helmclient.Client
	secrets    *kube.SecretClient
	apiCaller  *callback.Client
}

func NewReconciler(c client.Client, scheme *runtime.Scheme, restConfig *rest.Config) *TenantReconciler {
	return &TenantReconciler{
		Client:     c,
		Scheme:     scheme,
		RestConfig: restConfig,
		helm:       helmclient.NewClient(restConfig),
		secrets:    kube.NewSecretClient(c),
		apiCaller:  callback.NewClient(),
	}
}

func (r *TenantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Tenant{}).
		Complete(r)
}

func (r *TenantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var tenant v1alpha1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &tenant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// ── Deletion ──────────────────────────────────────────────────────────
	if !tenant.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &tenant)
	}

	// Ensure the finalizer is present before any provisioning work, so a
	// later deletion always goes through reconcileDelete's cleanup instead
	// of the CR simply vanishing from etcd with the vCluster still running.
	if !controllerutil.ContainsFinalizer(&tenant, v1alpha1.TenantFinalizer) {
		controllerutil.AddFinalizer(&tenant, v1alpha1.TenantFinalizer)
		if err := r.Update(ctx, &tenant); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Ready: nothing to do, unless this vCluster's Helm values are out of date.
	if tenant.Status.Phase == v1alpha1.TenantPhaseReady {
		if !valuesOutOfDate(&tenant) {
			return ctrl.Result{}, nil
		}
		return r.upgradeValues(ctx, &tenant)
	}

	// Determine derived names
	vclusterName, namespace := vClusterNames(&tenant)

	logger.Info("reconciling tenant", "tenant", tenant.Name, "phase", tenant.Status.Phase,
		"vcluster", vclusterName, "namespace", namespace)

	// ── Phase: Provisioning ──────────────────────────────────────────────────
	if tenant.Status.Phase == "" || tenant.Status.Phase == v1alpha1.TenantPhasePending {
		// Never install into a namespace another environment already runs
		// in: Helm would upgrade that environment's vCluster in place.
		owner, err := r.otherTenantUsing(ctx, &tenant, func(t *v1alpha1.Tenant) bool { return t.Status.Namespace == namespace })
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("list tenants: %w", err)
		}
		if owner != "" {
			return r.fail(ctx, &tenant, fmt.Sprintf("namespace %s already belongs to environment %s", namespace, owner))
		}
		if err := r.setStatus(ctx, &tenant, v1alpha1.TenantPhaseProvisioning, vclusterName, namespace, "", "installing vCluster via Helm"); err != nil {
			return ctrl.Result{}, err
		}

		// Ensure the target namespace exists
		if err := r.secrets.EnsureNamespace(ctx, namespace); err != nil {
			return r.fail(ctx, &tenant, fmt.Sprintf("create namespace %s: %v", namespace, err))
		}

		// Install or upgrade vCluster Helm release
		values, err := vclusterValues(&tenant.Spec)
		if err != nil {
			return r.fail(ctx, &tenant, fmt.Sprintf("invalid quota: %v", err))
		}
		if err := r.helm.InstallOrUpgrade(ctx, namespace, vclusterName, values); err != nil {
			logger.Error(err, "helm install/upgrade failed, requeueing")
			_ = r.setStatus(ctx, &tenant, v1alpha1.TenantPhaseProvisioning, vclusterName, namespace, "", fmt.Sprintf("helm error: %v — retrying", err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}

		logger.Info("vCluster Helm install triggered", "release", vclusterName)
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	// ── Phase: Wait for readiness ────────────────────────────────────────────
	if tenant.Status.Phase == v1alpha1.TenantPhaseProvisioning {
		ready, err := r.helm.IsReady(ctx, namespace, vclusterName)
		if err != nil {
			logger.Error(err, "checking vCluster readiness")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}
		if !ready {
			logger.Info("vCluster not yet ready, requeueing", "release", vclusterName)
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}

		// vCluster is deployed — extract the kubeconfig Secret it created
		kubeconfig, err := r.secrets.GetVClusterKubeconfig(ctx, namespace, vclusterName)
		if err != nil {
			logger.Error(err, "reading vCluster kubeconfig secret")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}
		if len(kubeconfig) == 0 {
			logger.Info("vCluster kubeconfig secret not ready yet, requeueing")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}

		// Store kubeconfig in kubeopera-system namespace
		secretName, err := r.secrets.StoreKubeconfig(ctx, kubeconfigSecretName(&tenant), tenant.Spec.CloudSpaceID, kubeconfig)
		if err != nil {
			return r.fail(ctx, &tenant, fmt.Sprintf("store kubeconfig: %v", err))
		}

		if err := r.setStatus(ctx, &tenant, v1alpha1.TenantPhaseInstallingFlux, vclusterName, namespace, secretName, "vCluster running, installing Flux"); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	// ── Phase: Installing Flux into the vCluster ─────────────────────────────
	if tenant.Status.Phase == v1alpha1.TenantPhaseInstallingFlux {
		vclusterRestConfig, err := r.vclusterRestConfig(ctx, kubeconfigSecretName(&tenant))
		if err != nil {
			logger.Error(err, "building vcluster rest config, requeueing")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}

		if err := flux.ApplyCore(ctx, vclusterRestConfig, "tenant-controller"); err != nil {
			logger.Error(err, "applying flux core manifest, requeueing")
			_ = r.setStatus(ctx, &tenant, v1alpha1.TenantPhaseInstallingFlux, vclusterName, namespace, "", fmt.Sprintf("flux apply error: %v — retrying", err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}

		healthy, err := flux.IsHealthy(ctx, vclusterRestConfig)
		if err != nil {
			logger.Error(err, "checking flux health, requeueing")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}
		if !healthy {
			logger.Info("flux not yet healthy in vcluster, requeueing")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}

		gitKey, err := r.secrets.GetGitCredentials(ctx, gitCredentialsSecretName)
		if err != nil {
			// Not something a requeue will fix on its own -- this Secret is
			// provisioned out-of-band, not by this controller -- but keep
			// retrying rather than Failed, since it's just as likely to be
			// provisioned moments after this reconcile as before it.
			logger.Error(err, "reading git credentials, requeueing")
			_ = r.setStatus(ctx, &tenant, v1alpha1.TenantPhaseInstallingFlux, vclusterName, namespace, "", fmt.Sprintf("waiting for %s/%s: %v", "kubeopera-system", gitCredentialsSecretName, err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}

		gitSecretData := map[string][]byte{
			"identity":    gitKey,
			"known_hosts": []byte(flux.GithubKnownHosts),
		}
		if err := flux.EnsureGitSecret(ctx, vclusterRestConfig, gitCredentialsSecretName, gitSecretData); err != nil {
			logger.Error(err, "provisioning git secret into vcluster, requeueing")
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}

		secretName := tenant.Status.KubeconfigSecret

		// Call kubeopera-api to update the CloudSpace record
		if err := r.apiCaller.UpdateCloudSpace(ctx, tenant.Spec.CloudSpaceID, callback.CloudSpaceUpdate{
			VClusterID:       vclusterName,
			Namespace:        namespace,
			KubeconfigSecret: secretName,
			Status:           "active",
		}); err != nil {
			// Non-fatal: the vCluster is running; the API update can be retried.
			// Log the error and set Ready anyway so we don't loop forever.
			logger.Error(err, "failed to notify kubeopera-api — continuing to Ready")
		}

		// Mark tenant Ready
		now := metav1.Now()
		tenant.Status.Phase = v1alpha1.TenantPhaseReady
		tenant.Status.VClusterName = vclusterName
		tenant.Status.Namespace = namespace
		tenant.Status.KubeconfigSecret = secretName
		tenant.Status.Message = "vCluster running, flux healthy"
		tenant.Status.LastSyncedAt = &now
		if err := r.Status().Update(ctx, &tenant); err != nil {
			return ctrl.Result{}, fmt.Errorf("update status to Ready: %w", err)
		}

		logger.Info("tenant provisioned successfully",
			"tenant", tenant.Name,
			"vcluster", vclusterName,
			"namespace", namespace,
			"kubeconfigSecret", secretName,
		)
		return ctrl.Result{}, nil
	}

	// ── Phase: Failed — allow manual re-trigger by resetting phase ──────────
	if tenant.Status.Phase == v1alpha1.TenantPhaseFailed {
		logger.Info("tenant in Failed state; patch spec to re-trigger", "tenant", tenant.Name)
		return ctrl.Result{}, nil
	}

	return ctrl.Result{}, nil
}

// reconcileDelete tears down a tenant's vCluster before letting the CR
// actually be removed from etcd (blocked by TenantFinalizer until this
// completes). Order: Helm uninstall -> delete the vcluster-{tenantName}
// namespace (and confirm it's actually gone, not just Delete-issued,
// before proceeding) -> delete the kubeconfig secret (best-effort) ->
// remove the finalizer.
func (r *TenantReconciler) reconcileDelete(ctx context.Context, tenant *v1alpha1.Tenant) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if !controllerutil.ContainsFinalizer(tenant, v1alpha1.TenantFinalizer) {
		return ctrl.Result{}, nil // nothing to clean up, let it be removed
	}

	vclusterName, namespace := vClusterNames(tenant)

	// Environments made before names were unique can share a namespace
	// (two cloudspaces that each had a "dev" environment). Deleting one of
	// them must not uninstall the vCluster the other still runs on.
	sharedWith, err := r.otherTenantUsing(ctx, tenant, func(t *v1alpha1.Tenant) bool { return t.Status.Namespace == namespace })
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("list tenants: %w", err)
	}
	if sharedWith != "" {
		logger.Info("vCluster namespace is shared with another environment; leaving it running", "namespace", namespace, "sharedWith", sharedWith)
		r.deleteKubeconfigUnlessShared(ctx, tenant)
		controllerutil.RemoveFinalizer(tenant, v1alpha1.TenantFinalizer)
		return ctrl.Result{}, r.Update(ctx, tenant)
	}

	if tenant.Status.Phase != v1alpha1.TenantPhaseDeleting {
		if tenant.Annotations == nil {
			tenant.Annotations = map[string]string{}
		}
		tenant.Annotations[deleteStartedAtAnnotation] = time.Now().UTC().Format(time.RFC3339)
		if err := r.Update(ctx, tenant); err != nil {
			return ctrl.Result{}, fmt.Errorf("record delete-started-at: %w", err)
		}
		if err := r.setStatus(ctx, tenant, v1alpha1.TenantPhaseDeleting, vclusterName, namespace, "", "deleting vCluster"); err != nil {
			return ctrl.Result{}, err
		}
	}

	if err := r.helm.Uninstall(ctx, namespace, vclusterName); err != nil {
		logger.Error(err, "helm uninstall failed, retrying")
		_ = r.setStatus(ctx, tenant, v1alpha1.TenantPhaseDeleting, vclusterName, namespace, "", fmt.Sprintf("uninstall error: %v — retrying", err))
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	// Namespace deletion is async -- Delete() returning doesn't mean the
	// namespace is actually gone yet (and it may be stuck in Terminating
	// on its own finalizers, e.g. PVC protection), so confirm before
	// proceeding to remove the kubeconfig secret and finalizer.
	deleted, err := r.secrets.DeleteNamespace(ctx, namespace)
	if err != nil {
		logger.Error(err, "delete namespace failed, retrying")
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}
	if !deleted {
		if r.pastDeleteGiveUpThreshold(tenant) {
			// Force-stripping the namespace's own finalizers (or the
			// stuck resource's) to push this through is a real footgun --
			// it can leave orphaned cloud resources like PVs behind.
			// Surface the stuck state for manual investigation instead of
			// silently retrying forever or guessing at a force-delete.
			logger.Info("namespace deletion stuck past give-up threshold, needs manual investigation", "namespace", namespace)
			_ = r.setStatus(ctx, tenant, v1alpha1.TenantPhaseDeleting, vclusterName, namespace, "",
				fmt.Sprintf("namespace %s has been stuck deleting for over %s -- likely a resource with its own finalizer (e.g. a PVC); needs manual investigation", namespace, deleteGiveUpAfter))
			return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
		}
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	r.deleteKubeconfigUnlessShared(ctx, tenant)

	controllerutil.RemoveFinalizer(tenant, v1alpha1.TenantFinalizer)
	if err := r.Update(ctx, tenant); err != nil {
		return ctrl.Result{}, err
	}

	logger.Info("tenant deleted", "tenant", tenant.Name, "vcluster", vclusterName, "namespace", namespace)
	return ctrl.Result{}, nil
}

func (r *TenantReconciler) pastDeleteGiveUpThreshold(tenant *v1alpha1.Tenant) bool {
	startedAt, err := time.Parse(time.RFC3339, tenant.Annotations[deleteStartedAtAnnotation])
	if err != nil {
		return false
	}
	return time.Since(startedAt) > deleteGiveUpAfter
}

// vclusterRestConfig builds a rest.Config pointed at the tenant's own
// vCluster (not the host cluster) from the kubeconfig this controller
// already stored for it -- re-reads on every call rather than caching,
// since InstallingFlux may span several reconciles across pod restarts.
func (r *TenantReconciler) vclusterRestConfig(ctx context.Context, secretName string) (*rest.Config, error) {
	kubeconfig, err := r.secrets.GetStoredKubeconfig(ctx, secretName)
	if err != nil {
		return nil, err
	}
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parse vcluster kubeconfig: %w", err)
	}
	return restConfig, nil
}

// ─── helpers ────────────────────────────────────────────────────────────────

func (r *TenantReconciler) setStatus(ctx context.Context, t *v1alpha1.Tenant, phase v1alpha1.TenantPhase, vcluster, namespace, secretName, msg string) error {
	t.Status.Phase = phase
	t.Status.VClusterName = vcluster
	t.Status.Namespace = namespace
	t.Status.Message = msg
	if secretName != "" {
		t.Status.KubeconfigSecret = secretName
	}
	return r.Status().Update(ctx, t)
}

func (r *TenantReconciler) fail(ctx context.Context, t *v1alpha1.Tenant, msg string) (ctrl.Result, error) {
	_ = r.setStatus(ctx, t, v1alpha1.TenantPhaseFailed, t.Status.VClusterName, t.Status.Namespace, "", msg)
	return ctrl.Result{}, fmt.Errorf("%s", msg)
}

// deleteKubeconfigUnlessShared removes the tenant's stored kubeconfig, unless
// another environment's status names the same Secret (older environments in
// one cloudspace shared "tenant-<cloudspace>-kubeconfig"). Failures are
// logged only: an orphaned Secret must not block deleting the CR.
func (r *TenantReconciler) deleteKubeconfigUnlessShared(ctx context.Context, tenant *v1alpha1.Tenant) {
	logger := log.FromContext(ctx)
	name := kubeconfigSecretName(tenant)
	sharedWith, err := r.otherTenantUsing(ctx, tenant, func(t *v1alpha1.Tenant) bool { return t.Status.KubeconfigSecret == name })
	if err != nil {
		logger.Error(err, "listing tenants before deleting kubeconfig secret, keeping it")
		return
	}
	if sharedWith != "" {
		logger.Info("kubeconfig secret is shared with another environment; keeping it", "secret", name, "sharedWith", sharedWith)
		return
	}
	if err := r.secrets.DeleteKubeconfigSecret(ctx, name); err != nil {
		logger.Error(err, "failed to delete kubeconfig secret, continuing")
	}
}

// otherTenantUsing returns the name of another Tenant for which match is
// true, or "" when there is none.
func (r *TenantReconciler) otherTenantUsing(ctx context.Context, self *v1alpha1.Tenant, match func(*v1alpha1.Tenant) bool) (string, error) {
	var list v1alpha1.TenantList
	if err := r.List(ctx, &list); err != nil {
		return "", err
	}
	for i := range list.Items {
		t := &list.Items[i]
		if t.Namespace == self.Namespace && t.Name == self.Name {
			continue
		}
		if match(t) {
			return t.Name, nil
		}
	}
	return "", nil
}

// vClusterNames gives a tenant's Helm release and host namespace. Once they
// are recorded in status they never change, so existing environments keep
// theirs. A new tenant's namespace comes from the CR's own name, which
// kubeopera-api makes unique per cloudspace (cs-<cloudspace>-<environment>).
// The environment name alone is not unique: two cloudspaces that each had a
// "dev" environment used to get the same vCluster.
func vClusterNames(t *v1alpha1.Tenant) (release, namespace string) {
	if t.Status.VClusterName != "" && t.Status.Namespace != "" {
		return t.Status.VClusterName, t.Status.Namespace
	}
	return vClusterReleaseName(t.Spec.TenantName), vClusterNamespace(t.Name)
}

// kubeconfigSecretName is the Secret in kubeopera-system that holds the
// tenant's vCluster kubeconfig: the one in status if set, otherwise one named
// after the CR, so each environment has its own.
func kubeconfigSecretName(t *v1alpha1.Tenant) string {
	if t.Status.KubeconfigSecret != "" {
		return t.Status.KubeconfigSecret
	}
	return dnsLabel(t.Name+"-kubeconfig", 253)
}

// dnsLabel caps s at max characters without leaving a trailing hyphen.
func dnsLabel(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	return strings.TrimRight(s, "-")
}

// vClusterReleaseName derives the Helm release name from a tenant name.
// Max 53 chars to satisfy Helm/DNS constraints.
func vClusterReleaseName(tenantName string) string {
	name := fmt.Sprintf("vc-%s", tenantName)
	if len(name) > 53 {
		name = name[:53]
	}
	return name
}

// vClusterNamespace returns the host-cluster namespace that the vCluster lives in.
func vClusterNamespace(name string) string {
	return dnsLabel(fmt.Sprintf("vcluster-%s", name), 63)
}

// valuesRevisionAnnotation records which DefaultValues a vCluster was last
// given. Helm only runs while provisioning, so without this a change to them
// would only ever reach new vClusters.
const valuesRevisionAnnotation = "kubeopera.io/vcluster-values-revision"

func valuesOutOfDate(tenant *v1alpha1.Tenant) bool {
	return tenant.Annotations[valuesRevisionAnnotation] != desiredValuesRevision(&tenant.Spec)
}

// upgradeValues brings a Ready vCluster's Helm values up to date, once. Its
// control plane restarts for a few minutes, and Flux in it crash-loops until
// it's back, but the apps it runs keep running.
func (r *TenantReconciler) upgradeValues(ctx context.Context, tenant *v1alpha1.Tenant) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	name, namespace := vClusterNames(tenant)
	values, err := vclusterValues(&tenant.Spec)
	if err != nil {
		// A bad quota can't be fixed by retrying; kubeopera-api validates it.
		logger.Error(err, "invalid quota, not upgrading", "release", name)
		return ctrl.Result{}, nil
	}
	// Namespaces made before the pod security labels existed get them here,
	// once, alongside the values upgrade.
	if err := r.secrets.EnsureNamespace(ctx, namespace); err != nil {
		logger.Error(err, "labelling vCluster namespace failed, requeueing", "release", name)
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}
	if err := r.helm.InstallOrUpgrade(ctx, namespace, name, values); err != nil {
		logger.Error(err, "upgrading vCluster values failed, requeueing", "release", name)
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}
	if tenant.Annotations == nil {
		tenant.Annotations = map[string]string{}
	}
	revision := desiredValuesRevision(&tenant.Spec)
	tenant.Annotations[valuesRevisionAnnotation] = revision
	if err := r.Update(ctx, tenant); err != nil {
		return ctrl.Result{}, fmt.Errorf("record values revision: %w", err)
	}
	logger.Info("upgraded vCluster values", "release", name, "revision", revision)
	return ctrl.Result{}, nil
}
