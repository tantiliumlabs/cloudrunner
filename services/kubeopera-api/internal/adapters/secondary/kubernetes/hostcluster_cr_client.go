package kubernetes

import (
	"context"
	"encoding/base64"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// fluxSystemNamespace is where the HOST cluster's own Flux instance
	// (and its git credentials Secret) lives -- a different namespace from
	// kubeopera-system, where every other Secret this file touches lives.
	fluxSystemNamespace   = "flux-system"
	fluxSystemSecretName  = "flux-system"
	gitOpsCredentialsName = "gitops-iac-credentials"
)

var hostClusterGVR = schema.GroupVersionResource{
	Group:    "kubeopera.io",
	Version:  "v1alpha1",
	Resource: "hostclusters",
}

// HostClusterSummary is the subset of a HostCluster CR's spec/status
// surfaced to callers polling for connect/provision progress -- read by
// ClusterHandler to keep the clusters table's status/message columns in
// sync with the CR (sync-on-read, the same pattern AppService.getAppSynced
// already established for apps, rather than a new background poller).
type HostClusterSummary struct {
	ClusterID string `json:"cluster_id"`
	Phase     string `json:"phase"`
	Message   string `json:"message,omitempty"`
}

// ProvisioningSpec mirrors host-cluster-controller's own
// v1alpha1.ProvisioningSpec (Tier 2, fresh/managed cluster creation) --
// populated only for mode=provision_vanilla/provision_eks.
type ProvisioningSpec struct {
	Topology             string
	NodeCount            int
	InstanceType         string
	KubernetesVersion    string
	CredentialRef        string
	TerraformEnvironment string
	// ControlPlaneCount is vanilla_kubeadm-only -- see
	// host-cluster-controller's own ProvisioningSpec doc comment. 0
	// defaults to 1.
	ControlPlaneCount int
}

// CreateHostCluster creates the HostCluster CR host-cluster-controller
// reconciles. The CR's own Kubernetes object name is clusterID directly
// (a UUID, already DNS-1123-safe -- no slugify/sanitize step needed, unlike
// Tenant's free-text tenantName). provisioning is nil for mode=
// connect_existing; connectKubeconfigSecretRef is empty for provision_*
// modes (there's no kubeconfig yet -- cluster-provisioner produces one).
func (c *CRClient) CreateHostCluster(ctx context.Context, clusterID, mode, provider, region, connectKubeconfigSecretRef, gitOpsRepoURL, gitOpsPath, gitCredentialsSecretRef, domain, registryPullSecretRef, adminEmail, adminUsername string, provisioning *ProvisioningSpec) (*HostClusterSummary, error) {
	ns := c.cfg.TenantNamespace // kubeopera-system -- same namespace HostCluster CRs and Tenant CRs both live in

	spec := map[string]interface{}{
		"clusterID":               clusterID,
		"mode":                    mode,
		"provider":                provider,
		"region":                  region,
		"gitOpsRepoURL":           gitOpsRepoURL,
		"gitOpsPath":              gitOpsPath,
		"gitCredentialsSecretRef": gitCredentialsSecretRef,
		"domain":                  domain,
	}
	if registryPullSecretRef != "" {
		spec["registryPullSecretRef"] = registryPullSecretRef
	}
	if adminEmail != "" {
		spec["adminEmail"] = adminEmail
	}
	if adminUsername != "" {
		spec["adminUsername"] = adminUsername
	}
	if connectKubeconfigSecretRef != "" {
		spec["connectKubeconfigSecretRef"] = connectKubeconfigSecretRef
	}
	if provisioning != nil {
		spec["provisioning"] = map[string]interface{}{
			"topology":             provisioning.Topology,
			"nodeCount":            provisioning.NodeCount,
			"instanceType":         provisioning.InstanceType,
			"kubernetesVersion":    provisioning.KubernetesVersion,
			"credentialRef":        provisioning.CredentialRef,
			"terraformEnvironment": provisioning.TerraformEnvironment,
			"controlPlaneCount":    provisioning.ControlPlaneCount,
		}
	}

	cr := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "kubeopera.io/v1alpha1",
			"kind":       "HostCluster",
			"metadata": map[string]interface{}{
				"name":      clusterID,
				"namespace": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
				},
			},
			"spec": spec,
		},
	}

	_, err := c.dynamic.Resource(hostClusterGVR).Namespace(ns).Create(ctx, cr, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create HostCluster CR %s: %w", clusterID, err)
	}
	return &HostClusterSummary{ClusterID: clusterID, Phase: "Pending"}, nil
}

// GetHostCluster fetches a single HostCluster CR's current status.
func (c *CRClient) GetHostCluster(ctx context.Context, clusterID string) (*HostClusterSummary, error) {
	item, err := c.dynamic.Resource(hostClusterGVR).Namespace(c.cfg.TenantNamespace).Get(ctx, clusterID, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
	message, _, _ := unstructured.NestedString(item.Object, "status", "message")
	return &HostClusterSummary{ClusterID: clusterID, Phase: phase, Message: message}, nil
}

// DeleteHostCluster deletes the HostCluster CR, triggering
// host-cluster-controller's finalizer-driven disconnect (removes the
// GitRepository/Kustomization CRs from the target and the kubeconfig
// Secret here -- deliberately does NOT touch anything actually running on
// the target cluster itself). Deletion is asynchronous -- callers should
// keep polling Get until the CR is actually gone. Treats "already gone" as
// success, matching DeleteTenant's own idempotent shape.
func (c *CRClient) DeleteHostCluster(ctx context.Context, clusterID string) error {
	err := c.dynamic.Resource(hostClusterGVR).Namespace(c.cfg.TenantNamespace).Delete(ctx, clusterID, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// EnsureConnectKubeconfigSecret stores the admin-supplied kubeconfig for a
// connect_existing HostCluster as an Opaque Secret in kubeopera-system,
// under key "kubeconfig" -- the input host-cluster-controller's
// ValidatingAccess phase reads (SecretClient.GetSourceKubeconfig). Returns
// the Secret name.
func (c *CRClient) EnsureConnectKubeconfigSecret(ctx context.Context, clusterID string, kubeconfig []byte) (string, error) {
	secretName := fmt.Sprintf("hostcluster-%s-input-kubeconfig", clusterID)
	if err := c.ensureOpaqueSecret(ctx, c.cfg.TenantNamespace, secretName, map[string][]byte{"kubeconfig": kubeconfig}); err != nil {
		return "", err
	}
	return secretName, nil
}

// EnsureGitOpsCredentialsSecret returns the name of a shared, idempotently-
// provisioned Secret in kubeopera-system holding the credentials any newly
// connected/provisioned HostCluster's Flux needs to pull from this
// platform's own default GitOps repo (cfg.HostClusterGitOpsRepoURL) --
// created once, reused by every HostCluster that doesn't override
// GitCredentialsSecretRef. Sourced by copying the HOST cluster's own real
// flux-system/flux-system Secret (the same credentials this cluster's own
// Flux instance already uses to pull that repo) rather than provisioning a
// separate, narrower-scoped credential -- a real, flagged limitation (that
// Secret is very likely write-scoped, since `flux bootstrap` itself needs
// to push, not just pull), not a minimal-privilege design; narrowing this
// is a reasonable follow-up, not required to make Tier 1 work.
func (c *CRClient) EnsureGitOpsCredentialsSecret(ctx context.Context) (string, error) {
	existing, err := c.dynamic.Resource(secretGVR).Namespace(c.cfg.TenantNamespace).Get(ctx, gitOpsCredentialsName, metav1.GetOptions{})
	if err == nil && existing != nil {
		return gitOpsCredentialsName, nil
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("get existing gitops credentials secret: %w", err)
	}

	source, err := c.dynamic.Resource(secretGVR).Namespace(fluxSystemNamespace).Get(ctx, fluxSystemSecretName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read source %s/%s secret: %w", fluxSystemNamespace, fluxSystemSecretName, err)
	}
	data, found, err := unstructured.NestedStringMap(source.Object, "data")
	if err != nil || !found {
		return "", fmt.Errorf("%s/%s secret has no data", fluxSystemNamespace, fluxSystemSecretName)
	}
	decoded := make(map[string][]byte, len(data))
	for k, v := range data {
		raw, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return "", fmt.Errorf("decode %s/%s key %q: %w", fluxSystemNamespace, fluxSystemSecretName, k, err)
		}
		decoded[k] = raw
	}

	if err := c.ensureOpaqueSecret(ctx, c.cfg.TenantNamespace, gitOpsCredentialsName, decoded); err != nil {
		return "", err
	}
	return gitOpsCredentialsName, nil
}

// EnsureRegistryPullSecret stores a customer-supplied container-registry
// pull credential (Phase 17, Stage 4) as an Opaque Secret in
// kubeopera-system, under keys "username"/"password" -- read by
// gitops-scaffolder's scaffold-runner (REGISTRY_USERNAME/REGISTRY_PASSWORD
// env vars) to seed the generated tree's ghcr-pull secrets, in place of
// tantiliumlabs's own default credential. Returns the Secret name.
func (c *CRClient) EnsureRegistryPullSecret(ctx context.Context, clusterID, username, password string) (string, error) {
	secretName := fmt.Sprintf("hostcluster-%s-registry-pull", clusterID)
	data := map[string][]byte{"username": []byte(username), "password": []byte(password)}
	if err := c.ensureOpaqueSecret(ctx, c.cfg.TenantNamespace, secretName, data); err != nil {
		return "", err
	}
	return secretName, nil
}

// EnsureGitCredentialSecret stores a customer-supplied Git token for a
// genuinely self-hosted GitOps repository (Phase 17, Stage 4) as an Opaque
// Secret in kubeopera-system, under key "password" -- matching
// EnsureGitOpsCredentialsSecret's own key convention, since both are read
// the same way by gitops-scaffolder's scaffold-runner (GIT_TOKEN, sourced
// from whichever of the two Secrets applies). Returns the Secret name.
func (c *CRClient) EnsureGitCredentialSecret(ctx context.Context, clusterID, token string) (string, error) {
	secretName := fmt.Sprintf("hostcluster-%s-git-credential", clusterID)
	if err := c.ensureOpaqueSecret(ctx, c.cfg.TenantNamespace, secretName, map[string][]byte{"password": []byte(token)}); err != nil {
		return "", err
	}
	return secretName, nil
}

// ensureOpaqueSecret creates or updates a plain Opaque Secret with the
// given byte-valued data, mirroring ensureRegistrySecret's exact
// get-then-create-or-update pattern in cr_client.go.
func (c *CRClient) ensureOpaqueSecret(ctx context.Context, ns, secretName string, data map[string][]byte) error {
	encoded := make(map[string]interface{}, len(data))
	for k, v := range data {
		encoded[k] = base64.StdEncoding.EncodeToString(v)
	}

	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]interface{}{
				"name":      secretName,
				"namespace": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
				},
			},
			"type": "Opaque",
			"data": encoded,
		},
	}

	existing, err := c.dynamic.Resource(secretGVR).Namespace(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get secret %s/%s: %w", ns, secretName, err)
		}
		if _, err := c.dynamic.Resource(secretGVR).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create secret %s/%s: %w", ns, secretName, err)
		}
		return nil
	}

	obj.SetResourceVersion(existing.GetResourceVersion())
	if _, err := c.dynamic.Resource(secretGVR).Namespace(ns).Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update secret %s/%s: %w", ns, secretName, err)
	}
	return nil
}
