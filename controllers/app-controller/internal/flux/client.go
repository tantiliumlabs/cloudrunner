package flux

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"
)

var (
	gitRepoGVK   = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository"}
	kustomizeGVK = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
)

// fluxNamespace is where GitRepository/Kustomization CR objects
// themselves live inside the tenant vCluster -- matching the standard
// Flux bootstrap convention (and where tenant-controller's
// EnsureGitSecret provisions the credentials Secret each of these
// GitRepositorys reference). Deliberately NOT driven by any per-app
// field: Flux's source-controller only ever looks up secretRef.name
// within the SAME namespace as the GitRepository object itself (Secrets
// are namespace-scoped, and source-controller enforces this same-
// namespace lookup as a security boundary rather than honoring a
// cross-namespace reference) -- confirmed live: a GitRepository created
// in a different namespace than its credentials Secret fails auth
// regardless of the secret's contents being otherwise correct. This is
// a separate concept from Kustomization.spec.targetNamespace below,
// which independently controls where the *applied app manifests* end
// up and is meant to vary per app.
const fluxNamespace = "flux-system"

// reconcileRequestAnnotation asks a Flux controller to reconcile now rather
// than at its next interval. Flux acts once on each new value.
const reconcileRequestAnnotation = "reconcile.fluxcd.io/requestedAt"

type Client struct {
	k8sClient client.Client
}

func NewClient(k8sClient client.Client) *Client {
	return &Client{k8sClient: k8sClient}
}

// KEDA is installed into a vCluster the first time something there needs it.
// Pinned to the version tested in a vCluster, with small requests, since it
// runs in the environment for as long as the environment exists.
const (
	kedaNamespace    = "keda"
	kedaRelease      = "keda"
	kedaChartVersion = "2.16.1"
	kedaChartRepo    = "https://kedacore.github.io/charts"
	kedaCRD          = "scaledobjects.keda.sh"
)

var (
	helmRepoGVK    = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "HelmRepository"}
	helmReleaseGVK = schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"}
	crdGVK         = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}
)

// EnsureKEDA installs KEDA through the vCluster's own Flux and reports whether
// its CRDs are there yet. Apps that use it aren't applied until they are:
// Flux rejects a whole Kustomization if one kind in it is unknown, then waits
// for its next interval. KEDA stays when the app is deleted, because other apps
// in the environment may be using it.
func (c *Client) EnsureKEDA(ctx context.Context) (bool, error) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: kedaNamespace}}
	if err := c.k8sClient.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return false, fmt.Errorf("create namespace %s: %w", kedaNamespace, err)
	}

	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(helmRepoGVK)
	repo.SetName(kedaRelease)
	repo.SetNamespace(kedaNamespace)
	if _, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, repo, func() error {
		return unstructured.SetNestedMap(repo.Object, map[string]interface{}{"interval": "1h", "url": kedaChartRepo}, "spec")
	}); err != nil {
		return false, fmt.Errorf("ensure KEDA HelmRepository: %w", err)
	}

	release := &unstructured.Unstructured{}
	release.SetGroupVersionKind(helmReleaseGVK)
	release.SetName(kedaRelease)
	release.SetNamespace(kedaNamespace)
	if _, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, release, func() error {
		return unstructured.SetNestedMap(release.Object, kedaReleaseSpec(), "spec")
	}); err != nil {
		return false, fmt.Errorf("ensure KEDA HelmRelease: %w", err)
	}

	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	err := c.k8sClient.Get(ctx, client.ObjectKey{Name: kedaCRD}, crd)
	if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check KEDA CRD: %w", err)
	}
	return true, nil
}

func kedaReleaseSpec() map[string]interface{} {
	requests := func(cpu, memory, cpuLimit, memoryLimit string) map[string]interface{} {
		return map[string]interface{}{
			"requests": map[string]interface{}{"cpu": cpu, "memory": memory},
			"limits":   map[string]interface{}{"cpu": cpuLimit, "memory": memoryLimit},
		}
	}
	return map[string]interface{}{
		"interval": "1h",
		"chart": map[string]interface{}{"spec": map[string]interface{}{
			"chart":     kedaRelease,
			"version":   kedaChartVersion,
			"sourceRef": map[string]interface{}{"kind": "HelmRepository", "name": kedaRelease},
		}},
		"install": map[string]interface{}{"crds": "Create"},
		"values": map[string]interface{}{"resources": map[string]interface{}{
			"operator":     requests("50m", "100Mi", "500m", "256Mi"),
			"metricServer": requests("50m", "64Mi", "500m", "256Mi"),
			"webhooks":     requests("10m", "64Mi", "200m", "128Mi"),
		}},
	}
}

// EnsureGitRepository creates or updates the Flux GitRepository CR for the
// app, in fluxNamespace (not any per-app namespace -- see that constant's
// comment for why). Call it after the push: each new generation of the app
// asks Flux to fetch at once, so a release or a rollback doesn't wait for
// the interval. The Kustomization follows the new revision by itself.
func (c *Client) EnsureGitRepository(ctx context.Context, app *v1alpha1.KubeOperaApp) error {
	interval := app.Spec.Flux.Interval
	if interval == "" {
		interval = "5m"
	}

	desired := &unstructured.Unstructured{}
	desired.SetGroupVersionKind(gitRepoGVK)
	desired.SetName(app.Name)
	desired.SetNamespace(fluxNamespace)

	_, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, desired, func() error {
		if err := unstructured.SetNestedField(desired.Object, app.Spec.Git.URL, "spec", "url"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, app.Spec.Git.Branch, "spec", "ref", "branch"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, interval, "spec", "interval"); err != nil {
			return err
		}
		// name-only: secretRef has no namespace field in real Flux
		// GitRepository CRDs -- it always resolves within the
		// GitRepository's own namespace (fluxNamespace, set above).
		secretRef := map[string]interface{}{
			"name": app.Spec.Git.SecretRef,
		}
		annotations := desired.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[reconcileRequestAnnotation] = fmt.Sprintf("generation-%d", app.Generation)
		desired.SetAnnotations(annotations)
		return unstructured.SetNestedMap(desired.Object, secretRef, "spec", "secretRef")
	})
	if err != nil {
		return fmt.Errorf("ensure GitRepository %s/%s: %w", fluxNamespace, app.Name, err)
	}
	return nil
}

// EnsureKustomization creates or updates the Flux Kustomization CR for the
// app. The CR object itself lives in fluxNamespace (same reasoning as
// EnsureGitRepository -- it references the GitRepository above by name,
// which Flux also resolves within its own namespace); spec.targetNamespace
// is the independent, genuinely per-app concept controlling where the
// *applied* Deployment/Service/Ingress end up.
func (c *Client) EnsureKustomization(ctx context.Context, app *v1alpha1.KubeOperaApp, gitPath string) error {
	targetNS := app.Spec.Flux.TargetNamespace
	if targetNS == "" {
		targetNS = app.Namespace
	}
	interval := app.Spec.Flux.Interval
	if interval == "" {
		interval = "5m"
	}

	desired := &unstructured.Unstructured{}
	desired.SetGroupVersionKind(kustomizeGVK)
	desired.SetName(app.Name)
	desired.SetNamespace(fluxNamespace)

	_, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, desired, func() error {
		if err := unstructured.SetNestedField(desired.Object, interval, "spec", "interval"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, app.Spec.Flux.Prune, "spec", "prune"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, targetNS, "spec", "targetNamespace"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, "./"+gitPath, "spec", "path"); err != nil {
			return err
		}
		sourceRef := map[string]interface{}{
			"kind": "GitRepository",
			"name": app.Name,
		}
		return unstructured.SetNestedMap(desired.Object, sourceRef, "spec", "sourceRef")
	})
	if err != nil {
		return fmt.Errorf("ensure Kustomization %s/%s: %w", fluxNamespace, app.Name, err)
	}
	return nil
}

// DeleteAppResources removes the app's Flux GitRepository and Kustomization
// CRs from the tenant vCluster. Kustomization.spec.prune is always true
// (EnsureKustomization above), and Flux's own finalizer already sits on the
// object, so deleting the Kustomization alone cascades to deleting
// everything it applied (Deployment/Service/Ingress/Namespace/etc.) -- this
// does not need to enumerate those separately. Treats "already gone" as
// success so a retry after partial cleanup (e.g. Kustomization deleted,
// GitRepository not yet) doesn't get stuck.
func (c *Client) DeleteAppResources(ctx context.Context, app *v1alpha1.KubeOperaApp) error {
	kustomization := &unstructured.Unstructured{}
	kustomization.SetGroupVersionKind(kustomizeGVK)
	kustomization.SetName(app.Name)
	kustomization.SetNamespace(fluxNamespace)
	if err := c.k8sClient.Delete(ctx, kustomization); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Kustomization %s/%s: %w", fluxNamespace, app.Name, err)
	}

	gitRepo := &unstructured.Unstructured{}
	gitRepo.SetGroupVersionKind(gitRepoGVK)
	gitRepo.SetName(app.Name)
	gitRepo.SetNamespace(fluxNamespace)
	if err := c.k8sClient.Delete(ctx, gitRepo); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete GitRepository %s/%s: %w", fluxNamespace, app.Name, err)
	}

	return nil
}

// GitRepositoryName returns the namespaced name of the GitRepository for status reporting.
func GitRepositoryName(app *v1alpha1.KubeOperaApp) string {
	return fmt.Sprintf("%s/%s", fluxNamespace, app.Name)
}

// KustomizationName returns the namespaced name of the Kustomization for status reporting.
func KustomizationName(app *v1alpha1.KubeOperaApp) string {
	return fmt.Sprintf("%s/%s", fluxNamespace, app.Name)
}

// unused import guard
var _ = metav1.Now
