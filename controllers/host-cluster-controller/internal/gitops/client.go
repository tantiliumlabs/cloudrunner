// Package gitops creates the Flux GitRepository/Kustomization CRs that
// point a target cluster's already-bootstrapped Flux instance at a real
// GitOps repository. Deliberately not a cross-module import of
// app-controller's own analogous internal/flux/client.go -- each service
// in this monorepo is its own isolated Go module with no real cross-module
// import available (see pkg/'s own doc comment) -- but follows the exact
// same CreateOrUpdate-on-unstructured pattern, adapted for one
// GitRepository/Kustomization pair per HostCluster rather than one per app.
package gitops

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

var (
	gitRepoGVK   = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository"}
	kustomizeGVK = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
)

// FluxNamespace is where GitRepository/Kustomization CR objects themselves
// live inside the target cluster -- the standard Flux bootstrap convention.
// Flux's source-controller only ever looks up secretRef.name within the
// same namespace as the GitRepository object itself, so this must match
// wherever EnsureGitSecret (o-apps/pkg/flux) put the credentials Secret.
const FluxNamespace = "flux-system"

// resourceName is used for both the GitRepository and Kustomization CRs --
// a HostCluster has exactly one of each (unlike app-controller's per-app
// CRs), so there's no need for a per-resource name.
const resourceName = "kubeopera"

type Client struct {
	k8sClient client.Client
}

func NewClient(k8sClient client.Client) *Client {
	return &Client{k8sClient: k8sClient}
}

// EnsureGitRepository creates or updates the Flux GitRepository CR pointing
// at repoURL/branch, authenticating via the Secret named secretRef (must
// already exist in FluxNamespace -- see EnsureGitSecret).
func (c *Client) EnsureGitRepository(ctx context.Context, repoURL, branch, secretRef string) error {
	desired := &unstructured.Unstructured{}
	desired.SetGroupVersionKind(gitRepoGVK)
	desired.SetName(resourceName)
	desired.SetNamespace(FluxNamespace)

	_, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, desired, func() error {
		if err := unstructured.SetNestedField(desired.Object, repoURL, "spec", "url"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, branch, "spec", "ref", "branch"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, "5m", "spec", "interval"); err != nil {
			return err
		}
		secretRefMap := map[string]interface{}{"name": secretRef}
		return unstructured.SetNestedMap(desired.Object, secretRefMap, "spec", "secretRef")
	})
	if err != nil {
		return fmt.Errorf("ensure GitRepository %s/%s: %w", FluxNamespace, resourceName, err)
	}
	return nil
}

// EnsureKustomization creates or updates the Flux Kustomization CR pointed
// at gitPath within the GitRepository created by EnsureGitRepository.
func (c *Client) EnsureKustomization(ctx context.Context, gitPath string) error {
	desired := &unstructured.Unstructured{}
	desired.SetGroupVersionKind(kustomizeGVK)
	desired.SetName(resourceName)
	desired.SetNamespace(FluxNamespace)

	_, err := controllerutil.CreateOrUpdate(ctx, c.k8sClient, desired, func() error {
		if err := unstructured.SetNestedField(desired.Object, "5m", "spec", "interval"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, true, "spec", "prune"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(desired.Object, "./"+gitPath, "spec", "path"); err != nil {
			return err
		}
		sourceRef := map[string]interface{}{"kind": "GitRepository", "name": resourceName}
		return unstructured.SetNestedMap(desired.Object, sourceRef, "spec", "sourceRef")
	})
	if err != nil {
		return fmt.Errorf("ensure Kustomization %s/%s: %w", FluxNamespace, resourceName, err)
	}
	return nil
}

// IsKustomizationReady reports whether a named Kustomization (namespace/
// name -- not necessarily the "kubeopera" one this Client's own Ensure*
// methods manage; the generated tree's own nested flux-system/gotk-sync.yaml
// creates further Kustomizations, e.g. "apps", that this checks directly)
// has condition Ready=True. Used by Stage 3's admin-bootstrap gate: don't
// call authapi until its own Kustomization has actually converged.
func (c *Client) IsKustomizationReady(ctx context.Context, namespace, name string) (bool, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(kustomizeGVK)
	if err := c.k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get Kustomization %s/%s: %w", namespace, name, err)
	}

	conditions, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !found {
		return false, nil
	}
	for _, c := range conditions {
		cond, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if cond["type"] == "Ready" && cond["status"] == "True" {
			return true, nil
		}
	}
	return false, nil
}

// DeleteResources removes the GitRepository/Kustomization CRs from the
// target. Kustomization.spec.prune is always true (EnsureKustomization
// above) and Flux's own finalizer already sits on the object, so deleting
// the Kustomization alone cascades to deleting everything it applied --
// this does not enumerate those separately. Treats "already gone" as
// success so a retry after partial cleanup doesn't get stuck.
func (c *Client) DeleteResources(ctx context.Context) error {
	kustomization := &unstructured.Unstructured{}
	kustomization.SetGroupVersionKind(kustomizeGVK)
	kustomization.SetName(resourceName)
	kustomization.SetNamespace(FluxNamespace)
	if err := c.k8sClient.Delete(ctx, kustomization); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Kustomization %s/%s: %w", FluxNamespace, resourceName, err)
	}

	gitRepo := &unstructured.Unstructured{}
	gitRepo.SetGroupVersionKind(gitRepoGVK)
	gitRepo.SetName(resourceName)
	gitRepo.SetNamespace(FluxNamespace)
	if err := c.k8sClient.Delete(ctx, gitRepo); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete GitRepository %s/%s: %w", FluxNamespace, resourceName, err)
	}
	return nil
}
