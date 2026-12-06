package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"
	fluxclient "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/internal/flux"
	gitclient "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/internal/git"
	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/generator"
)

// appCleanupFinalizer holds CR deletion until this controller has removed
// the app's Flux GitRepository/Kustomization from the tenant vCluster --
// see the DeletionTimestamp branch in Reconcile.
const appCleanupFinalizer = "kubeopera.io/app-cleanup"

type KubeOperaAppReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	git    *gitclient.Client
}

func NewReconciler(c client.Client, scheme *runtime.Scheme) *KubeOperaAppReconciler {
	return &KubeOperaAppReconciler{
		Client: c,
		Scheme: scheme,
		git:    gitclient.NewClient(c),
	}
}

func (r *KubeOperaAppReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		// Without this, every Status().Update() this reconciler performs
		// (Generating -> Syncing -> Ready, three per successful run) is
		// itself a watch event that re-triggers Reconcile -- live-verified
		// this produced an unbroken self-sustaining loop, re-pushing to git
		// and re-ensuring Flux CRs every cycle forever, with a steady
		// stream of resourceVersion conflict errors from reconciles racing
		// the informer cache. GenerationChangedPredicate only lets spec
		// changes (which bump .metadata.generation) through; pure status
		// writes don't.
		For(&v1alpha1.KubeOperaApp{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *KubeOperaAppReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var app v1alpha1.KubeOperaApp
	if err := r.Get(ctx, req.NamespacedName, &app); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Deletion path: without this, the CR is removed by ordinary Kubernetes
	// garbage collection with no callback into this controller at all --
	// nothing ever tells Flux (still happily reconciling the same git path
	// inside the tenant vCluster) to stop, so the Deployment/Service/Pods
	// keep running forever. Live-confirmed this was happening for real
	// (kubeopera-web and 3 other apps still Running days after "deletion").
	if !app.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&app, appCleanupFinalizer) {
			targetClient, err := r.resolveTargetClient(ctx, app.Spec.CloudSpaceID, app.Spec.TenantCRName)
			if err != nil {
				logger.Error(err, "cleanup: no target vCluster available, requeueing")
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			if err := fluxclient.NewClient(targetClient).DeleteAppResources(ctx, &app); err != nil {
				logger.Error(err, "cleanup: delete Flux resources failed, requeueing")
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			// The app's namespace is created directly by ensureTenantNamespace
			// below (not applied by Flux, for ordering reasons -- see that
			// func's comment), so it's never one of the Kustomization's own
			// pruned resources and needs its own explicit delete here. Live-
			// confirmed this gap: a very-freshly-created-then-deleted app left
			// an empty namespace behind even with DeleteAppResources above
			// (Flux hadn't reconciled it into its tracked set yet).
			ns := app.Spec.Schema.App.Namespace
			if ns == "" {
				ns = app.Namespace
			}
			namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
			if err := targetClient.Delete(ctx, namespace); err != nil && !apierrors.IsNotFound(err) {
				logger.Error(err, "cleanup: delete tenant namespace failed, requeueing")
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			controllerutil.RemoveFinalizer(&app, appCleanupFinalizer)
			if err := r.Update(ctx, &app); err != nil {
				return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&app, appCleanupFinalizer) {
		controllerutil.AddFinalizer(&app, appCleanupFinalizer)
		if err := r.Update(ctx, &app); err != nil {
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
	}

	// Step 1: set phase Generating
	if err := r.setPhase(ctx, &app, v1alpha1.PhaseGenerating, "generating manifests"); err != nil {
		return ctrl.Result{}, err
	}

	// Step 2: generate manifests in memory
	gen := generator.NewInMemory()
	if err := gen.Generate(app.Spec.Schema); err != nil {
		return r.fail(ctx, &app, fmt.Sprintf("manifest generation failed: %v", err))
	}
	manifests := gen.Manifests()

	// Step 2.5: secret variables. The manifests reference the app's env
	// Secret, so don't push them until the Sealed Secrets controller has
	// unsealed the revision this spec expects.
	if ready, err := r.envSecretReady(ctx, &app); err != nil {
		logger.Error(err, "check env secret failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	} else if !ready {
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseSyncing, "waiting for secret variables to be unsealed")
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// Step 3: set phase Syncing
	if err := r.setPhase(ctx, &app, v1alpha1.PhaseSyncing, "pushing manifests to git"); err != nil {
		return ctrl.Result{}, err
	}

	// Step 4: compute git path and push
	ns := app.Spec.Schema.App.Namespace
	if ns == "" {
		ns = app.Namespace
	}
	gitPath := fmt.Sprintf("apps/%s/%s", ns, app.Name)

	if err := r.git.PushManifests(ctx, app.Spec.Git, gitPath, manifests); err != nil {
		logger.Error(err, "git push failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Step 4.5: resolve the target vCluster for this app's CloudSpace. The
	// vCluster must already exist and be Ready — never auto-provisioned here.
	targetClient, err := r.resolveTargetClient(ctx, app.Spec.CloudSpaceID, app.Spec.TenantCRName)
	if err != nil {
		logger.Error(err, "no target vCluster available, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	targetFlux := fluxclient.NewClient(targetClient)

	// Step 4.6: ensure the app's namespace exists inside the tenant vCluster
	// (don't wait for Flux's own async reconcile of the git-committed
	// Namespace manifest, which could be minutes away on its default
	// interval), and copy any registry-credentials Secret in alongside it
	// -- both must exist before Flux applies a Pod spec that references
	// them.
	if err := r.ensureTenantNamespace(ctx, targetClient, ns); err != nil {
		logger.Error(err, "ensure tenant namespace failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	if err := r.ensureRegistrySecret(ctx, targetClient, &app, ns); err != nil {
		logger.Error(err, "ensure registry secret failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	if err := r.ensureEnvSecret(ctx, targetClient, &app, ns); err != nil {
		logger.Error(err, "ensure env secret failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Step 5: ensure Flux GitRepository (inside the tenant's vCluster)
	if err := targetFlux.EnsureGitRepository(ctx, &app); err != nil {
		logger.Error(err, "flux GitRepository ensure failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Step 5.5: the autoscaler, for an app that scales with a queue. Hold the
	// app here until it's there: see EnsureKEDA.
	if app.Spec.Schema.App.ScaledObject.Enabled {
		ready, err := targetFlux.EnsureKEDA(ctx)
		if err != nil {
			logger.Error(err, "ensure KEDA failed, requeueing")
			_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if !ready {
			_ = r.setPhase(ctx, &app, v1alpha1.PhaseSyncing, "installing the queue autoscaler")
			return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
		}
	}

	// Step 6: ensure Flux Kustomization (inside the tenant's vCluster)
	if err := targetFlux.EnsureKustomization(ctx, &app, gitPath); err != nil {
		logger.Error(err, "flux Kustomization ensure failed, requeueing")
		_ = r.setPhase(ctx, &app, v1alpha1.PhaseFailed, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Step 7: set phase Ready
	now := metav1.Now()
	app.Status.Phase = v1alpha1.PhaseReady
	app.Status.GitPath = gitPath
	app.Status.FluxGitRepository = fluxclient.GitRepositoryName(&app)
	app.Status.FluxKustomization = fluxclient.KustomizationName(&app)
	app.Status.Message = "synced"
	app.Status.LastSyncedAt = &now
	app.Status.ObservedGeneration = app.Generation
	app.Status.Image = ""
	if len(app.Spec.Schema.App.Containers) > 0 {
		app.Status.Image = app.Spec.Schema.App.Containers[0].Image
	}

	if err := r.Status().Update(ctx, &app); err != nil {
		return ctrl.Result{}, fmt.Errorf("update status: %w", err)
	}

	logger.Info("reconciled", "gitPath", gitPath, "phase", v1alpha1.PhaseReady)
	return ctrl.Result{}, nil
}

// ensureTenantNamespace creates the app's target namespace inside the
// tenant vCluster if it doesn't already exist. Without this, the namespace
// only comes into existence asynchronously whenever Flux gets around to
// applying the git-committed Namespace manifest (generator.go's
// writeNamespace) -- fine for the app's own Deployment/Service/Ingress
// (Flux creates the namespace and everything else together in the same
// apply), but the registry secret below can't wait for that: it needs a
// namespace to land in right now, in this same reconcile.
func (r *KubeOperaAppReconciler) ensureTenantNamespace(ctx context.Context, targetClient client.Client, ns string) error {
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
	_, err := controllerutil.CreateOrUpdate(ctx, targetClient, namespace, func() error {
		return nil // nothing to mutate on an already-existing namespace
	})
	if err != nil {
		return fmt.Errorf("ensure namespace %s: %w", ns, err)
	}
	return nil
}

// ensureRegistrySecret copies the private-registry credentials Secret
// kubeopera-api created on the HOST cluster (in this CR's own namespace,
// named by Spec.Registry.SecretRef) into a same-named Secret inside the
// tenant vCluster's app namespace, so the Pod there can actually
// authenticate the image pull. No-ops when SecretRef is empty (public
// image, the common case) -- the git-committed manifest's
// imagePullSecrets only ever names a Secret when one was actually created.
func (r *KubeOperaAppReconciler) ensureRegistrySecret(ctx context.Context, targetClient client.Client, app *v1alpha1.KubeOperaApp, ns string) error {
	if app.Spec.Registry.SecretRef == "" {
		return nil
	}

	var hostSecret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: app.Spec.Registry.SecretRef, Namespace: app.Namespace}, &hostSecret); err != nil {
		return fmt.Errorf("get registry secret %s/%s: %w", app.Namespace, app.Spec.Registry.SecretRef, err)
	}

	tenantSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: app.Spec.Registry.SecretRef, Namespace: ns}}
	_, err := controllerutil.CreateOrUpdate(ctx, targetClient, tenantSecret, func() error {
		tenantSecret.Type = hostSecret.Type
		tenantSecret.Data = hostSecret.Data
		return nil
	})
	if err != nil {
		return fmt.Errorf("create/update registry secret %s/%s in tenant vCluster: %w", ns, app.Spec.Registry.SecretRef, err)
	}
	return nil
}

func (r *KubeOperaAppReconciler) setPhase(ctx context.Context, app *v1alpha1.KubeOperaApp, phase v1alpha1.Phase, msg string) error {
	app.Status.Phase = phase
	app.Status.Message = msg
	return r.Status().Update(ctx, app)
}

func (r *KubeOperaAppReconciler) fail(ctx context.Context, app *v1alpha1.KubeOperaApp, msg string) (ctrl.Result, error) {
	_ = r.setPhase(ctx, app, v1alpha1.PhaseFailed, msg)
	return ctrl.Result{}, fmt.Errorf("%s", msg)
}
