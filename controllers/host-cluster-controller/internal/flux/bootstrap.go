// Package flux installs and health-checks Flux's core controllers
// (source-controller, kustomize-controller, and their supporting CRDs/RBAC)
// against an arbitrary target cluster, using a rest.Config the caller
// resolves (a tenant's vCluster kubeconfig, a connected host cluster's
// kubeconfig, etc.) -- never the calling controller's own in-cluster
// config. A GitRepository/Kustomization CR created afterward (by whichever
// controller owns that concern for its own use case) is what actually
// applies real manifests via that Flux instance.
//
// Canonical source for this package lives here (o-apps/pkg/flux) -- each
// consumer is its own isolated Go module with its own CI Docker build
// context (no real cross-module import available without bigger infra/CI
// changes), so consumers vendor a synced copy via
// scripts/sync-shared-packages.sh rather than importing this module
// directly. Edit here, then run that script and commit the result in every
// consumer.
package flux

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

// Namespace is where Flux's own controllers and CRs (GitRepository,
// Kustomization, and their credentials Secret) live inside the target
// cluster -- the standard Flux bootstrap convention, matching the flux2
// Helm chart's own default release namespace. Distinct from a
// Kustomization's own spec.targetNamespace, which controls where the
// *applied application manifests* end up, not where Flux itself or its CRs
// run.
const Namespace = "flux-system"

// controllersToCheck are the two Deployments a GitRepository/Kustomization
// pair actually depends on. The flux2 Helm chart (see helm_install.go) also
// installs helm-controller, notification-controller, and the
// image-{reflector,automation}-controller pair (Flux's full default bundle,
// matching what `flux install` produces) -- keeping the bundle intact rather
// than hand-pruning it avoids the RBAC aggregation and CRD-completeness
// gotchas of maintaining a trimmed values override; the extra idle
// controllers are an acceptable per-target cost for a correctness/
// maintainability trade worth making.
var controllersToCheck = []string{"source-controller", "kustomize-controller"}

var fluxLog = ctrl.Log.WithName("flux")

// ApplyCore installs Flux's core controllers into the cluster described by
// restConfig, via InstallFluxViaHelm (see helm_install.go). Idempotent --
// safe to call on every reconcile while waiting for the install to converge.
// Kept as a thin wrapper under its original name so both existing call
// sites (host-cluster-controller, tenant-controller) need no signature
// change for this swap from a raw-manifest server-side apply to a real Helm
// install of Flux's own official chart.
func ApplyCore(ctx context.Context, restConfig *rest.Config, fieldManager string) error {
	return InstallFluxViaHelm(ctx, restConfig, fieldManager)
}

// IsHealthy reports whether source-controller and kustomize-controller
// both have at least one available replica in flux-system.
func IsHealthy(ctx context.Context, restConfig *rest.Config) (bool, error) {
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return false, fmt.Errorf("build clientset: %w", err)
	}

	for _, name := range controllersToCheck {
		dep, err := clientset.AppsV1().Deployments(Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get deployment %s/%s: %w", Namespace, name, err)
		}
		if !deploymentAvailable(dep) {
			return false, nil
		}
	}
	return true, nil
}

func deploymentAvailable(dep *appsv1.Deployment) bool {
	for _, cond := range dep.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return dep.Status.AvailableReplicas > 0
}
