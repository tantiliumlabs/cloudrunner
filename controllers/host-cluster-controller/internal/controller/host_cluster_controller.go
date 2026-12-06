package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/api/v1alpha1"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/adminbootstrap"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/clusterprovisioner"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/flux"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/gitops"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/kube"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/scaffolder"
)

// systemNamespace mirrors internal/kube's own identical, unexported
// constant -- where every Secret this controller manages on the HOST
// cluster lives (kubeconfig, git credentials, and now the generated admin
// password). Kept as a second literal rather than exporting kube's own,
// matching this codebase's general preference for small, explicit
// constants over cross-package coupling for a single string.
const systemNamespace = "kubeopera-system"

// gitCredentialsTargetSecretName is the name EnsureGitSecret creates the
// git-credentials Secret under, inside the target's own flux-system
// namespace -- must match whatever name the GitRepository CR's
// spec.secretRef references (see gitops.Client.EnsureGitRepository, which
// is always called with this same constant).
const gitCredentialsTargetSecretName = "kubeopera-gitops-source"

const (
	requeueReady = 0                // no requeue when done
	requeueFast  = 15 * time.Second // poll while an async step (Flux install, reachability) converges
	requeueError = 30 * time.Second // back-off on transient errors

	// validateAccessStartedAtAnnotation records when ValidatingAccess first
	// started, so a persistently-unreachable connect_existing kubeconfig
	// (bad creds, wrong endpoint -- nothing a retry will fix) is given up
	// on after a bounded time instead of retrying forever with no visible
	// end state. Mirrors tenant-controller's own delete-give-up pattern.
	validateAccessStartedAtAnnotation = "kubeopera.io/validate-access-started-at"
	validateAccessGiveUpAfter         = 5 * time.Minute

	deleteStartedAtAnnotation = "kubeopera.io/delete-started-at"
	deleteGiveUpAfter         = 15 * time.Minute

	// provisionJobIDAnnotation records the cluster-provisioner job this CR
	// is waiting on -- Provisioning may span many reconciles (a real
	// Terraform apply is a 10-40+ minute operation), so this has to
	// survive pod restarts the same way validateAccessStartedAtAnnotation
	// does.
	provisionJobIDAnnotation = "kubeopera.io/provision-job-id"

	// scaffoldJobIDAnnotation is provisionJobIDAnnotation's sibling for
	// GeneratingGitOpsTree -- a scaffold run's own two-pass sequencing
	// (Phase 17, Stage 2c) can take several minutes, so this survives pod
	// restarts the same way.
	scaffoldJobIDAnnotation = "kubeopera.io/scaffold-job-id"
)

// HostClusterReconciler bootstraps Flux (and, once healthy, points it at a
// real GitOps repo) on a cluster connected via mode=connect_existing, or
// provisioned fresh (Tier 2) via cluster-provisioner.
type HostClusterReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	secrets     *kube.SecretClient
	provisioner *clusterprovisioner.Client
	scaffold    *scaffolder.Client
}

func NewReconciler(c client.Client, scheme *runtime.Scheme, provisioner *clusterprovisioner.Client, scaffold *scaffolder.Client) *HostClusterReconciler {
	return &HostClusterReconciler{
		Client:      c,
		Scheme:      scheme,
		secrets:     kube.NewSecretClient(c),
		provisioner: provisioner,
		scaffold:    scaffold,
	}
}

func (r *HostClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.HostCluster{}).
		Complete(r)
}

func (r *HostClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var hc v1alpha1.HostCluster
	if err := r.Get(ctx, req.NamespacedName, &hc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// ── Deletion ──────────────────────────────────────────────────────────
	if !hc.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &hc)
	}

	// Ensure the finalizer is present before any work, so a later deletion
	// always goes through reconcileDelete's cleanup instead of the CR
	// simply vanishing from etcd.
	if !controllerutil.ContainsFinalizer(&hc, v1alpha1.HostClusterFinalizer) {
		controllerutil.AddFinalizer(&hc, v1alpha1.HostClusterFinalizer)
		if err := r.Update(ctx, &hc); err != nil {
			return ctrl.Result{}, err
		}
	}

	if hc.Status.Phase == v1alpha1.HostClusterPhaseReady {
		return ctrl.Result{}, nil // idempotent no-op
	}

	logger.Info("reconciling host cluster", "name", hc.Name, "mode", hc.Spec.Mode, "phase", hc.Status.Phase)

	switch {
	case hc.Status.Phase == "" || hc.Status.Phase == v1alpha1.HostClusterPhasePending:
		return r.reconcilePending(ctx, &hc)
	case hc.Status.Phase == v1alpha1.HostClusterPhaseValidatingAccess:
		return r.reconcileValidatingAccess(ctx, &hc)
	case hc.Status.Phase == v1alpha1.HostClusterPhaseBootstrappingFlux:
		return r.reconcileBootstrappingFlux(ctx, &hc)
	case hc.Status.Phase == v1alpha1.HostClusterPhaseGeneratingGitOpsTree:
		return r.reconcileGeneratingGitOpsTree(ctx, &hc)
	case hc.Status.Phase == v1alpha1.HostClusterPhaseInstallingKubeOpera:
		return r.reconcileInstallingKubeOpera(ctx, &hc)
	case hc.Status.Phase == v1alpha1.HostClusterPhaseFailed:
		logger.Info("host cluster in Failed state; patch spec/status to re-trigger", "name", hc.Name)
		return ctrl.Result{}, nil
	case hc.Status.Phase == v1alpha1.HostClusterPhaseProvisioning:
		return r.reconcileProvisioning(ctx, &hc)
	}

	return ctrl.Result{}, nil
}

// ── Phase: Pending ───────────────────────────────────────────────────────

func (r *HostClusterReconciler) reconcilePending(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	// Workload clusters (tenant-owned, for vCluster placement) get their own
	// phase path in a later step. Until then, refuse them here rather than
	// let them fall into the platform-install path below, which would try
	// to install a whole platform onto a tenant's cluster.
	if msg := unsupportedYet(&hc.Spec); msg != "" {
		return r.fail(ctx, hc, msg)
	}
	if hc.Spec.Mode != v1alpha1.HostClusterModeConnectExisting {
		return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseProvisioning, "", "starting Terraform provisioning")
	}
	return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseValidatingAccess, "", "checking connectivity to the supplied kubeconfig")
}

// unsupportedYet names a spec this controller version can't act on safely.
func unsupportedYet(spec *v1alpha1.HostClusterSpec) string {
	if spec.EffectivePurpose() == v1alpha1.HostClusterPurposeWorkload {
		return "workload clusters are not supported by this controller version yet"
	}
	if spec.Mode == v1alpha1.HostClusterModeConnectEKS {
		return "mode connect_eks requires purpose=workload, which this controller version does not support yet"
	}
	return ""
}

// ── Phase: Provisioning (Tier 2) ─────────────────────────────────────────

// reconcileProvisioning drives a fresh/managed cluster's Terraform apply
// via cluster-provisioner. A real apply is a 10-40+ minute operation
// spanning many reconciles, so the job ID is tracked in an annotation
// (provisionJobIDAnnotation) the same way validateAccessStartedAtAnnotation
// tracks ValidatingAccess's own give-up window -- CR status/annotations,
// not controller memory, since this pod can restart mid-provision.
func (r *HostClusterReconciler) reconcileProvisioning(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if r.provisioner == nil {
		return r.fail(ctx, hc, "cluster-provisioner is not configured on this controller")
	}
	if hc.Spec.Provisioning == nil {
		return r.fail(ctx, hc, "mode requires spec.provisioning to be set")
	}

	jobID := hc.Annotations[provisionJobIDAnnotation]
	if jobID == "" {
		topology := hc.Spec.Provisioning.Topology
		if topology == "" {
			if hc.Spec.Mode == v1alpha1.HostClusterModeProvisionEKS {
				topology = "eks"
			} else {
				topology = "vanilla_kubeadm"
			}
		}
		newJobID, err := r.provisioner.Start(ctx, clusterprovisioner.StartInput{
			ClusterID:            hc.Spec.ClusterID,
			Topology:             topology,
			Provider:             hc.Spec.Provider,
			Region:               hc.Spec.Region,
			NodeCount:            hc.Spec.Provisioning.NodeCount,
			InstanceType:         hc.Spec.Provisioning.InstanceType,
			KubernetesVersion:    hc.Spec.Provisioning.KubernetesVersion,
			CredentialID:         hc.Spec.Provisioning.CredentialRef,
			TerraformEnvironment: hc.Spec.Provisioning.TerraformEnvironment,
			ControlPlaneCount:    hc.Spec.Provisioning.ControlPlaneCount,
		})
		if err != nil {
			logger.Error(err, "starting terraform provisioning, will retry", "name", hc.Name)
			_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseProvisioning, "", fmt.Sprintf("failed to start provisioning, retrying: %v", err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}
		if hc.Annotations == nil {
			hc.Annotations = map[string]string{}
		}
		hc.Annotations[provisionJobIDAnnotation] = newJobID
		if err := r.Update(ctx, hc); err != nil {
			return ctrl.Result{}, err
		}
		return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseProvisioning, "", "terraform apply started, this can take 10-40+ minutes")
	}

	job, err := r.provisioner.GetStatus(ctx, jobID)
	if err != nil {
		logger.Error(err, "polling provisioning status, will retry", "name", hc.Name)
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	switch job.Status {
	case "failed":
		return r.fail(ctx, hc, fmt.Sprintf("terraform provisioning failed: %s", job.Message))
	case "succeeded":
		kubeconfig, err := r.provisioner.GetKubeconfig(ctx, jobID)
		if err != nil {
			logger.Error(err, "fetching kubeconfig from cluster-provisioner, will retry", "name", hc.Name)
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}
		secretName, err := r.secrets.StoreKubeconfig(ctx, hc.Spec.ClusterID, kubeconfig)
		if err != nil {
			return r.fail(ctx, hc, fmt.Sprintf("store provisioned kubeconfig: %v", err))
		}
		logger.Info("terraform provisioning succeeded", "name", hc.Name)
		return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseBootstrappingFlux, secretName, "cluster provisioned, installing Flux")
	default:
		msg := fmt.Sprintf("terraform provisioning in progress (%s)", job.Status)
		if job.Message != "" {
			msg = fmt.Sprintf("%s: %s", msg, job.Message)
		}
		_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseProvisioning, "", msg)
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}
}

// ── Phase: ValidatingAccess ──────────────────────────────────────────────

// reconcileValidatingAccess is the most likely real-world failure point
// (unreachable endpoint, bad TLS, expired token) -- kubeopera-api already
// confirmed the supplied kubeconfig at least *parses* before creating this
// CR, so a failure here means the target is genuinely unreachable, not
// malformed input. Retries with backoff for a bounded time (some failures
// really are transient -- a momentary network blip) before giving up with
// a specific, actionable message rather than looping forever.
func (r *HostClusterReconciler) reconcileValidatingAccess(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	kubeconfig, err := r.secrets.GetSourceKubeconfig(ctx, hc.Spec.ConnectKubeconfigSecretRef)
	if err != nil {
		return r.fail(ctx, hc, fmt.Sprintf("read supplied kubeconfig: %v", err))
	}

	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		// A kubeconfig that fails to even parse into a rest.Config is a
		// permanent input problem (kubeopera-api's own YAML-parse check
		// only confirms it's valid YAML, not a valid kubeconfig shape) --
		// no amount of retrying fixes this, so fail immediately rather
		// than waiting out the full give-up window.
		return r.fail(ctx, hc, fmt.Sprintf("supplied kubeconfig is not usable: %v", err))
	}
	restConfig.Timeout = 10 * time.Second

	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return r.fail(ctx, hc, fmt.Sprintf("build client from supplied kubeconfig: %v", err))
	}

	if _, err := clientset.Discovery().ServerVersion(); err != nil {
		logger.Error(err, "target cluster unreachable, will retry", "name", hc.Name)
		if r.pastGiveUpThreshold(hc, validateAccessStartedAtAnnotation, validateAccessGiveUpAfter) {
			return r.fail(ctx, hc, fmt.Sprintf("target cluster still unreachable after %s: %v", validateAccessGiveUpAfter, err))
		}
		if err := r.markAttemptStarted(ctx, hc, validateAccessStartedAtAnnotation); err != nil {
			return ctrl.Result{}, err
		}
		_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseValidatingAccess, "", fmt.Sprintf("target cluster unreachable, retrying: %v", err))
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	secretName, err := r.secrets.StoreKubeconfig(ctx, hc.Spec.ClusterID, kubeconfig)
	if err != nil {
		return r.fail(ctx, hc, fmt.Sprintf("store confirmed-reachable kubeconfig: %v", err))
	}

	logger.Info("target cluster reachable", "name", hc.Name)
	return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseBootstrappingFlux, secretName, "target reachable, installing Flux")
}

// ── Phase: BootstrappingFlux ─────────────────────────────────────────────

func (r *HostClusterReconciler) reconcileBootstrappingFlux(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	targetConfig, err := r.targetRestConfig(ctx, hc)
	if err != nil {
		logger.Error(err, "building target rest config, requeueing")
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	if err := flux.ApplyCore(ctx, targetConfig, "host-cluster-controller"); err != nil {
		logger.Error(err, "applying flux core manifest, requeueing")
		_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseBootstrappingFlux, hc.Status.KubeconfigSecret, fmt.Sprintf("flux apply error: %v — retrying", err))
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	healthy, err := flux.IsHealthy(ctx, targetConfig)
	if err != nil {
		logger.Error(err, "checking flux health, requeueing")
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}
	if !healthy {
		logger.Info("flux not yet healthy on target, requeueing", "name", hc.Name)
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	gitData, err := r.secrets.GetGitCredentialData(ctx, hc.Spec.GitCredentialsSecretRef)
	if err != nil {
		// Not something a requeue alone fixes -- this Secret is
		// provisioned out-of-band by kubeopera-api, not by this
		// controller -- but keep retrying rather than Failed, since it's
		// just as likely to appear moments after this reconcile as before.
		logger.Error(err, "reading git credentials, requeueing")
		_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseBootstrappingFlux, hc.Status.KubeconfigSecret,
			fmt.Sprintf("waiting for git credentials secret %s: %v", hc.Spec.GitCredentialsSecretRef, err))
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	if err := flux.EnsureGitSecret(ctx, targetConfig, gitCredentialsTargetSecretName, gitData); err != nil {
		logger.Error(err, "provisioning git secret on target, requeueing")
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	logger.Info("flux healthy on target", "name", hc.Name)
	return r.setStatusFlux(ctx, hc, v1alpha1.HostClusterPhaseGeneratingGitOpsTree, true, "flux healthy, generating this environment's GitOps tree")
}

// ── Phase: GeneratingGitOpsTree ──────────────────────────────────────────

// reconcileGeneratingGitOpsTree calls gitops-scaffolder to generate and push
// a complete, customer-specific Flux tree at spec.gitOpsPath (Phase 17,
// Stage 4) -- structurally identical to reconcileProvisioning's own
// job-ID-annotation + fast-requeue polling shape, since a scaffold run's
// two-pass sequencing (Stage 2c) can span several minutes, same class of
// operation as a Terraform apply.
func (r *HostClusterReconciler) reconcileGeneratingGitOpsTree(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if r.scaffold == nil {
		return r.fail(ctx, hc, "gitops-scaffolder is not configured on this controller")
	}
	if hc.Spec.Domain == "" {
		return r.fail(ctx, hc, "spec.domain is required to generate this environment's GitOps tree")
	}

	jobID := hc.Annotations[scaffoldJobIDAnnotation]
	if jobID == "" {
		slug := strings.TrimPrefix(hc.Spec.GitOpsPath, "fluxcd/clusters/")
		newJobID, err := r.scaffold.Start(ctx, scaffolder.StartInput{
			ClusterID:                 hc.Spec.ClusterID,
			Slug:                      slug,
			Domain:                    hc.Spec.Domain,
			Region:                    hc.Spec.Region,
			TargetKubeconfigSecretRef: hc.Status.KubeconfigSecret,
			GitRepoURL:                hc.Spec.GitOpsRepoURL,
			GitCredentialSecretRef:    hc.Spec.GitCredentialsSecretRef,
			RegistryPullSecretRef:     hc.Spec.RegistryPullSecretRef,
		})
		if err != nil {
			logger.Error(err, "starting gitops-scaffolder, will retry", "name", hc.Name)
			_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseGeneratingGitOpsTree, hc.Status.KubeconfigSecret, fmt.Sprintf("failed to start GitOps tree generation, retrying: %v", err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}
		if hc.Annotations == nil {
			hc.Annotations = map[string]string{}
		}
		hc.Annotations[scaffoldJobIDAnnotation] = newJobID
		if err := r.Update(ctx, hc); err != nil {
			return ctrl.Result{}, err
		}
		return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseGeneratingGitOpsTree, hc.Status.KubeconfigSecret, "generating this environment's GitOps tree")
	}

	job, err := r.scaffold.GetStatus(ctx, jobID)
	if err != nil {
		logger.Error(err, "polling gitops-scaffolder status, will retry", "name", hc.Name)
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	switch job.Status {
	case "failed":
		return r.fail(ctx, hc, fmt.Sprintf("gitops tree generation failed: %s", job.Message))
	case "succeeded":
		logger.Info("gitops tree generated and pushed", "name", hc.Name)
		return r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseInstallingKubeOpera, hc.Status.KubeconfigSecret, "gitops tree ready, pointing Flux at it")
	default:
		msg := fmt.Sprintf("generating GitOps tree (%s)", job.Status)
		if job.Message != "" {
			msg = fmt.Sprintf("%s: %s", msg, job.Message)
		}
		_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseGeneratingGitOpsTree, hc.Status.KubeconfigSecret, msg)
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}
}

// ── Phase: InstallingKubeOpera ───────────────────────────────────────────

// reconcileInstallingKubeOpera creates the GitRepository/Kustomization CRs
// pointing the target's now-healthy Flux at the tree GeneratingGitOpsTree
// just pushed, then moves straight to Ready.
//
// Deliberate MVP scope note: Ready here means "Flux is healthy and pointed
// at the right place," not "the Kustomization's own Ready condition is
// true and KubeOpera's services are confirmed running" -- confirming the
// latter is future work, but with GeneratingGitOpsTree now populating
// spec.gitOpsPath for real before this phase ever runs, "the right place"
// is no longer a bare assumption the way it was before Stage 4. This
// mirrors the same precedent already established by Tenant.Status.Phase=
// Ready, which only ever asserted "vCluster running, flux healthy," never
// that the tenant's own eventual app deployments had succeeded.
func (r *HostClusterReconciler) reconcileInstallingKubeOpera(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	targetConfig, err := r.targetRestConfig(ctx, hc)
	if err != nil {
		logger.Error(err, "building target rest config, requeueing")
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}
	targetClient, err := client.New(targetConfig, client.Options{})
	if err != nil {
		logger.Error(err, "building target client, requeueing")
		return ctrl.Result{RequeueAfter: requeueFast}, nil
	}

	// GeneratingGitOpsTree's own generated tree self-bootstraps from its
	// own flux-system/ subdirectory (see tools/generate-gitops-env's
	// writeFluxSystem, matching exactly how clusters/development/
	// flux-system/gotk-sync.yaml's own path is
	// "./fluxcd/clusters/development/flux-system") -- point the outer
	// Kustomization at that subdirectory, not spec.gitOpsPath's root.
	gc := gitops.NewClient(targetClient)
	if err := gc.EnsureGitRepository(ctx, hc.Spec.GitOpsRepoURL, "main", gitCredentialsTargetSecretName); err != nil {
		logger.Error(err, "ensuring GitRepository on target, requeueing")
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}
	if err := gc.EnsureKustomization(ctx, hc.Spec.GitOpsPath+"/flux-system"); err != nil {
		logger.Error(err, "ensuring Kustomization on target, requeueing")
		return ctrl.Result{RequeueAfter: requeueError}, nil
	}

	// ── Stage 3: one-time super-admin bootstrap ──────────────────────────
	// Only when both AdminEmail/AdminUsername are set, and only once
	// (guarded on AdminPasswordSecretRef being empty -- see
	// adminbootstrap.GenerateAndBootstrap's own doc comment on why calling
	// it twice would be a real, silent problem, not just wasted work).
	adminMsg := "no super-admin account requested (adminEmail/adminUsername unset) -- this install has no way to log in yet"
	if hc.Spec.AdminEmail != "" && hc.Spec.AdminUsername != "" && hc.Status.AdminPasswordSecretRef == "" {
		ready, err := gc.IsKustomizationReady(ctx, gitops.FluxNamespace, "apps")
		if err != nil {
			logger.Error(err, "checking apps Kustomization readiness, requeueing")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}
		if !ready {
			logger.Info("waiting for apps Kustomization to become Ready before bootstrapping the admin account", "name", hc.Name)
			_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseInstallingKubeOpera, hc.Status.KubeconfigSecret, "flux pointed at the gitops tree, waiting for apps to reconcile before creating the admin account")
			return ctrl.Result{RequeueAfter: requeueFast}, nil
		}

		targetClientset, err := kubernetes.NewForConfig(targetConfig)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("build target clientset for admin bootstrap: %w", err)
		}
		secretName, err := adminbootstrap.GenerateAndBootstrap(ctx, targetClientset, r.Client, systemNamespace, hc.Spec.ClusterID, hc.Spec.AdminEmail, hc.Spec.AdminUsername)
		if err != nil {
			logger.Error(err, "bootstrapping admin account, will retry", "name", hc.Name)
			_, _ = r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseInstallingKubeOpera, hc.Status.KubeconfigSecret, fmt.Sprintf("apps ready, admin bootstrap failed, retrying: %v", err))
			return ctrl.Result{RequeueAfter: requeueError}, nil
		}
		hc.Status.AdminPasswordSecretRef = secretName
		adminMsg = fmt.Sprintf("super-admin account %s created -- retrieve the password from secret %s/%s", hc.Spec.AdminEmail, systemNamespace, secretName)
		logger.Info("admin account bootstrapped", "name", hc.Name, "email", hc.Spec.AdminEmail)
	}

	now := metav1.Now()
	hc.Status.Phase = v1alpha1.HostClusterPhaseReady
	hc.Status.FluxHealthy = true
	hc.Status.Message = fmt.Sprintf("flux healthy, pointed at %s (%s). %s", hc.Spec.GitOpsRepoURL, hc.Spec.GitOpsPath, adminMsg)
	hc.Status.LastReconciledAt = &now
	if err := r.Status().Update(ctx, hc); err != nil {
		return ctrl.Result{}, fmt.Errorf("update status to Ready: %w", err)
	}

	logger.Info("host cluster connected and pointed at GitOps repo", "name", hc.Name,
		"gitOpsRepoURL", hc.Spec.GitOpsRepoURL, "gitOpsPath", hc.Spec.GitOpsPath)
	return ctrl.Result{}, nil
}

// ── Deletion ──────────────────────────────────────────────────────────────

// reconcileDelete disconnects a HostCluster without touching what's
// actually running on the target -- deliberately different from
// tenant-controller's own reconcileDelete, which tears the vCluster down
// entirely. A connected external cluster may still be in active use by its
// owner outside of KubeOpera; "disconnect" must not be destructive to it.
// A separate, explicitly-labeled "fully tear down" action is a distinct,
// out-of-scope capability for a later phase.
func (r *HostClusterReconciler) reconcileDelete(ctx context.Context, hc *v1alpha1.HostCluster) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if !controllerutil.ContainsFinalizer(hc, v1alpha1.HostClusterFinalizer) {
		return ctrl.Result{}, nil // nothing to clean up, let it be removed
	}

	if hc.Status.Phase != v1alpha1.HostClusterPhaseDeleting {
		if err := r.markAttemptStarted(ctx, hc, deleteStartedAtAnnotation); err != nil {
			return ctrl.Result{}, err
		}
		if _, err := r.setStatus(ctx, hc, v1alpha1.HostClusterPhaseDeleting, hc.Status.KubeconfigSecret, "disconnecting"); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Best-effort: the target may already be unreachable (that's a valid
	// reason to disconnect it in the first place), so a failure removing
	// its GitRepository/Kustomization CRs doesn't block finalizer removal
	// past a bounded retry window -- an orphaned CR pointed at a Secret
	// this cluster is about to delete is low-risk, unlike tenant-
	// controller's own namespace-deletion case (which risks leaking real
	// running workloads/cloud resources if given up on too early).
	if targetConfig, err := r.targetRestConfig(ctx, hc); err == nil {
		if targetClient, err := client.New(targetConfig, client.Options{}); err == nil {
			if err := gitops.NewClient(targetClient).DeleteResources(ctx); err != nil {
				logger.Error(err, "deleting GitRepository/Kustomization on target, continuing anyway", "name", hc.Name)
			}
		}
	}

	if err := r.secrets.DeleteKubeconfigSecret(ctx, hc.Spec.ClusterID); err != nil {
		logger.Error(err, "failed to delete kubeconfig secret, continuing", "name", hc.Name)
	}

	controllerutil.RemoveFinalizer(hc, v1alpha1.HostClusterFinalizer)
	if err := r.Update(ctx, hc); err != nil {
		return ctrl.Result{}, err
	}

	logger.Info("host cluster disconnected", "name", hc.Name)
	return ctrl.Result{}, nil
}

// ── helpers ──────────────────────────────────────────────────────────────

// targetRestConfig builds a rest.Config pointed at the connected cluster
// (never the host cluster this controller itself runs in) from the
// kubeconfig already confirmed-reachable and stored in ValidatingAccess.
// Re-reads on every call rather than caching, since BootstrappingFlux/
// InstallingKubeOpera may span several reconciles across pod restarts.
func (r *HostClusterReconciler) targetRestConfig(ctx context.Context, hc *v1alpha1.HostCluster) (*rest.Config, error) {
	kubeconfig, err := r.secrets.GetStoredKubeconfig(ctx, hc.Spec.ClusterID)
	if err != nil {
		return nil, err
	}
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parse stored target kubeconfig: %w", err)
	}
	return restConfig, nil
}

func (r *HostClusterReconciler) setStatus(ctx context.Context, hc *v1alpha1.HostCluster, phase v1alpha1.HostClusterPhase, secretName, msg string) (ctrl.Result, error) {
	hc.Status.Phase = phase
	hc.Status.Message = msg
	if secretName != "" {
		hc.Status.KubeconfigSecret = secretName
	}
	now := metav1.Now()
	hc.Status.LastReconciledAt = &now
	if err := r.Status().Update(ctx, hc); err != nil {
		return ctrl.Result{}, err
	}
	requeue := requeueFast
	if phase == v1alpha1.HostClusterPhaseReady || phase == v1alpha1.HostClusterPhaseFailed {
		requeue = requeueReady
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *HostClusterReconciler) setStatusFlux(ctx context.Context, hc *v1alpha1.HostCluster, phase v1alpha1.HostClusterPhase, fluxHealthy bool, msg string) (ctrl.Result, error) {
	hc.Status.FluxHealthy = fluxHealthy
	return r.setStatus(ctx, hc, phase, "", msg)
}

func (r *HostClusterReconciler) fail(ctx context.Context, hc *v1alpha1.HostCluster, msg string) (ctrl.Result, error) {
	hc.Status.Phase = v1alpha1.HostClusterPhaseFailed
	hc.Status.Message = msg
	now := metav1.Now()
	hc.Status.LastReconciledAt = &now
	_ = r.Status().Update(ctx, hc)
	return ctrl.Result{}, fmt.Errorf("%s", msg)
}

func (r *HostClusterReconciler) markAttemptStarted(ctx context.Context, hc *v1alpha1.HostCluster, annotation string) error {
	if hc.Annotations != nil {
		if _, exists := hc.Annotations[annotation]; exists {
			return nil
		}
	}
	if hc.Annotations == nil {
		hc.Annotations = map[string]string{}
	}
	hc.Annotations[annotation] = time.Now().UTC().Format(time.RFC3339)
	return r.Update(ctx, hc)
}

func (r *HostClusterReconciler) pastGiveUpThreshold(hc *v1alpha1.HostCluster, annotation string, threshold time.Duration) bool {
	startedAt, err := time.Parse(time.RFC3339, hc.Annotations[annotation])
	if err != nil {
		return false
	}
	return time.Since(startedAt) > threshold
}
