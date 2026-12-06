package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var tenantListGVK = schema.GroupVersionKind{
	Group:   "kubeopera.io",
	Version: "v1alpha1",
	Kind:    "TenantList",
}

var tenantGVK = schema.GroupVersionKind{
	Group:   "kubeopera.io",
	Version: "v1alpha1",
	Kind:    "Tenant",
}

// cloudSpaceIDLabel is the label kubeopera-api sets on every Tenant CR it
// creates, keyed by the CloudSpace the vCluster belongs to. It's the join
// key between an app's Spec.CloudSpaceID and the Tenant CRs in-cluster.
const cloudSpaceIDLabel = "kubeopera.io/cloudspace-id"

// tenantKubeconfigNamespace is where tenant-controller stores each
// provisioned vCluster's kubeconfig Secret (tenant-{cloudSpaceID}-kubeconfig).
const tenantKubeconfigNamespace = "kubeopera-system"

// errNoReadyTenant indicates the CloudSpace has no vCluster in phase Ready
// yet. app-controller never auto-provisions one — the caller should fail the
// KubeOperaApp and requeue so it self-heals once a vCluster becomes Ready.
type errNoReadyTenant struct {
	cloudSpaceID string
}

func (e *errNoReadyTenant) Error() string {
	return fmt.Sprintf("no Ready vCluster found for cloudspace %s — provision one before creating apps", e.cloudSpaceID)
}

// resolveTargetClient finds the vCluster provisioned for cloudSpaceID and
// returns a client scoped to it, by reading the Tenant CR directly via
// app-controller's own in-cluster client (same host cluster, different CRD
// group) rather than calling out to kubeopera-api/auth-service. When
// tenantCRName is set (a CloudSpace can legitimately own more than one
// Tenant CR/vCluster), it resolves that specific one by name instead of
// listing and taking the first Ready match -- non-deterministic whenever
// more than one exists. Empty tenantCRName keeps the old behavior, for
// apps/CRs created before this field existed.
func (r *KubeOperaAppReconciler) resolveTargetClient(ctx context.Context, cloudSpaceID, tenantCRName string) (client.Client, error) {
	if tenantCRName != "" {
		return r.resolveTargetClientByName(ctx, cloudSpaceID, tenantCRName)
	}

	var tenants unstructured.UnstructuredList
	tenants.SetGroupVersionKind(tenantListGVK)
	if err := r.List(ctx, &tenants, client.MatchingLabels{cloudSpaceIDLabel: cloudSpaceID}); err != nil {
		return nil, fmt.Errorf("list tenants for cloudspace %s: %w", cloudSpaceID, err)
	}

	for _, t := range tenants.Items {
		if targetClient, err := r.buildClientFromTenant(ctx, t); err == nil {
			return targetClient, nil
		} else if !isSkippableTenant(err) {
			return nil, err
		}
	}

	return nil, &errNoReadyTenant{cloudSpaceID: cloudSpaceID}
}

// resolveTargetClientByName Gets the named Tenant CR directly instead of
// listing+filtering -- deterministic when a CloudSpace owns multiple
// vClusters. Verifies the CR's cloudspace-id label matches cloudSpaceID (the
// same ownership check cr_client.go's GetTenant already does on the
// kubeopera-api side) so a caller can't target another CloudSpace's vCluster
// by guessing its Tenant CR name.
func (r *KubeOperaAppReconciler) resolveTargetClientByName(ctx context.Context, cloudSpaceID, tenantCRName string) (client.Client, error) {
	var t unstructured.Unstructured
	t.SetGroupVersionKind(tenantGVK)
	if err := r.Get(ctx, types.NamespacedName{Name: tenantCRName, Namespace: tenantKubeconfigNamespace}, &t); err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", tenantCRName, err)
	}
	if t.GetLabels()[cloudSpaceIDLabel] != cloudSpaceID {
		return nil, &errNoReadyTenant{cloudSpaceID: cloudSpaceID}
	}

	targetClient, err := r.buildClientFromTenant(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("tenant %s not usable: %w", tenantCRName, err)
	}
	return targetClient, nil
}

// errTenantNotReady/errTenantNoKubeconfig let resolveTargetClient's list
// loop distinguish "this particular Tenant isn't usable yet, try the next
// one" from a real error worth aborting on.
var errTenantNotReady = fmt.Errorf("tenant not Ready")
var errTenantNoKubeconfig = fmt.Errorf("tenant has no kubeconfig secret yet")

func isSkippableTenant(err error) bool {
	return err == errTenantNotReady || err == errTenantNoKubeconfig
}

// buildClientFromTenant builds a controller-runtime client scoped to one
// Tenant CR's vCluster, from its exported kubeconfig Secret.
func (r *KubeOperaAppReconciler) buildClientFromTenant(ctx context.Context, t unstructured.Unstructured) (client.Client, error) {
	phase, _, _ := unstructured.NestedString(t.Object, "status", "phase")
	if phase != "Ready" {
		return nil, errTenantNotReady
	}

	secretName, _, _ := unstructured.NestedString(t.Object, "status", "kubeconfigSecret")
	if secretName == "" {
		return nil, errTenantNoKubeconfig
	}

	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: tenantKubeconfigNamespace}, &secret); err != nil {
		return nil, fmt.Errorf("get kubeconfig secret %s/%s: %w", tenantKubeconfigNamespace, secretName, err)
	}

	restCfg, err := clientcmd.RESTConfigFromKubeConfig(secret.Data["kubeconfig"])
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig from secret %s: %w", secretName, err)
	}

	targetClient, err := client.New(restCfg, client.Options{})
	if err != nil {
		return nil, fmt.Errorf("build client for tenant %s: %w", t.GetName(), err)
	}
	return targetClient, nil
}
