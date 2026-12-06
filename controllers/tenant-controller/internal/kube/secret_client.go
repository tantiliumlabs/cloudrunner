package kube

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const systemNamespace = "kubeopera-system"

// SecretClient manages K8s Secrets for tenant kubeconfigs.
type SecretClient struct {
	k8s client.Client
}

func NewSecretClient(k8s client.Client) *SecretClient {
	return &SecretClient{k8s: k8s}
}

// GetVClusterKubeconfig reads the kubeconfig that vCluster exports after install.
//
// vCluster stores the kubeconfig in a Secret named "vc-{releaseName}" inside the
// vCluster namespace, under key "config". This is the standard naming used by
// vCluster ≤ 0.19.x. vCluster ≥ 0.20 uses the same name but the exportKubeConfig
// option must be enabled (set in DefaultValues).
func (s *SecretClient) GetVClusterKubeconfig(ctx context.Context, namespace, releaseName string) ([]byte, error) {
	secretName := fmt.Sprintf("vc-%s", releaseName)
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: namespace}, &secret); err != nil {
		if errors.IsNotFound(err) {
			return nil, nil // not ready yet
		}
		return nil, fmt.Errorf("get vcluster kubeconfig secret %s/%s: %w", namespace, secretName, err)
	}

	kubeconfig, ok := secret.Data["config"]
	if !ok || len(kubeconfig) == 0 {
		return nil, nil // secret exists but kubeconfig not populated yet
	}

	rewritten, err := rewriteServerToInClusterService(kubeconfig, releaseName, namespace)
	if err != nil {
		return nil, fmt.Errorf("rewrite vcluster kubeconfig server URL: %w", err)
	}
	return rewritten, nil
}

// rewriteServerToInClusterService replaces vCluster's exported "server:
// https://localhost:8443" (meant for `vcluster connect`'s local
// port-forward, useless to any other in-cluster caller -- confirmed live:
// tenant-controller's own Flux bootstrap couldn't reach it) with the
// vCluster's real in-cluster Service DNS name, so this kubeconfig is
// actually usable by anything running inside the host cluster: this
// controller's own later use, and kubeopera-api's VClusterHandler.
// Kubeconfig, whose doc comment already (incorrectly, until this fix)
// claimed the stored kubeconfig pointed here.
func rewriteServerToInClusterService(kubeconfig []byte, releaseName, namespace string) ([]byte, error) {
	cfg, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig: %w", err)
	}

	// Short 2-label form (no ".svc.cluster.local" suffix) -- still
	// resolves correctly via in-cluster DNS search paths, and confirmed
	// live as the exact form vCluster's own serving cert SANs cover
	// ("DNS:<release>.<namespace>", not the fully-qualified form); the
	// fully-qualified form is present for the bare "kubernetes" identity
	// but not for the release-named one.
	server := fmt.Sprintf("https://%s.%s:443", releaseName, namespace)
	for _, cluster := range cfg.Clusters {
		cluster.Server = server
	}

	return clientcmd.Write(*cfg)
}

// StoreKubeconfig persists the tenant kubeconfig in the named Secret in
// kubeopera-system, labelled with its cloudspace. Returns the Secret name.
func (s *SecretClient) StoreKubeconfig(ctx context.Context, secretName, cloudSpaceID string, kubeconfig []byte) (string, error) {
	if err := s.ensureNamespace(ctx, systemNamespace); err != nil {
		return "", err
	}

	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: systemNamespace,
			Labels: map[string]string{
				"kubeopera.io/tenant-id":  cloudSpaceID,
				"kubeopera.io/managed-by": "tenant-controller",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"kubeconfig": kubeconfig,
		},
	}

	var existing corev1.Secret
	err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: systemNamespace}, &existing)
	if errors.IsNotFound(err) {
		if err := s.k8s.Create(ctx, desired); err != nil {
			return "", fmt.Errorf("create kubeconfig secret: %w", err)
		}
		return secretName, nil
	}
	if err != nil {
		return "", fmt.Errorf("get kubeconfig secret: %w", err)
	}

	existing.Data = desired.Data
	if err := s.k8s.Update(ctx, &existing); err != nil {
		return "", fmt.Errorf("update kubeconfig secret: %w", err)
	}
	return secretName, nil
}

// GetStoredKubeconfig reads back the kubeconfig this controller itself
// stored via StoreKubeconfig, for use after a reconcile restart (the
// InstallingFlux phase needs it again on every requeue, not just the
// reconcile that first extracted it from the vCluster).
func (s *SecretClient) GetStoredKubeconfig(ctx context.Context, secretName string) ([]byte, error) {
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: systemNamespace}, &secret); err != nil {
		return nil, fmt.Errorf("get stored kubeconfig secret %s/%s: %w", systemNamespace, secretName, err)
	}
	kubeconfig, ok := secret.Data["kubeconfig"]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", systemNamespace, secretName)
	}
	return kubeconfig, nil
}

// GetGitCredentials reads the ssh-privatekey used to authenticate to
// kubeopera-tenant-apps, from a Secret this controller does not own or
// create itself (provisioned once, out-of-band, alongside the repo).
func (s *SecretClient) GetGitCredentials(ctx context.Context, secretName string) ([]byte, error) {
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: systemNamespace}, &secret); err != nil {
		return nil, fmt.Errorf("get git credentials secret %s/%s: %w", systemNamespace, secretName, err)
	}
	key, ok := secret.Data["ssh-privatekey"]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s has no ssh-privatekey key", systemNamespace, secretName)
	}
	return key, nil
}

// EnsureNamespace creates the namespace if it does not exist and keeps its
// pod security labels in place (idempotent).
func (s *SecretClient) EnsureNamespace(ctx context.Context, namespace string) error {
	return s.ensureNamespace(ctx, namespace)
}

// PodSecurityLabels make Kubernetes enforce the "baseline" Pod Security
// Standard in a vCluster's host namespace, where every tenant pod is synced
// to. Baseline refuses privileged containers, host paths, host networking and
// host PID/IPC: the ways a pod reaches the node and, from there, other
// tenants. "restricted" is reported (warn, audit) but not enforced yet: the
// vCluster control plane and many app images run as root.
var PodSecurityLabels = map[string]string{
	"pod-security.kubernetes.io/enforce":         "baseline",
	"pod-security.kubernetes.io/enforce-version": "latest",
	"pod-security.kubernetes.io/warn":            "restricted",
	"pod-security.kubernetes.io/warn-version":    "latest",
	"pod-security.kubernetes.io/audit":           "restricted",
	"pod-security.kubernetes.io/audit-version":   "latest",
}

// DeleteNamespace deletes the namespace if it exists. Returns (true, nil)
// once the namespace is confirmed gone (either already absent, or a Delete
// was issued and namespace deletion never blocks on the caller re-checking
// -- see the false branches below); returns (false, nil) if the namespace
// still exists (freshly Delete'd, or already Terminating on its own
// finalizers, e.g. a stuck PVC) so the caller can requeue and check again.
func (s *SecretClient) DeleteNamespace(ctx context.Context, namespace string) (bool, error) {
	var ns corev1.Namespace
	err := s.k8s.Get(ctx, types.NamespacedName{Name: namespace}, &ns)
	if errors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("get namespace %s: %w", namespace, err)
	}
	if ns.Status.Phase == corev1.NamespaceTerminating {
		return false, nil // already deleting, still in progress
	}
	if err := s.k8s.Delete(ctx, &ns); err != nil && !errors.IsNotFound(err) {
		return false, fmt.Errorf("delete namespace %s: %w", namespace, err)
	}
	return false, nil // Delete just issued; confirm gone on a later reconcile
}

// DeleteKubeconfigSecret removes the named kubeconfig Secret from
// kubeopera-system. No-op (not an error) if already absent.
func (s *SecretClient) DeleteKubeconfigSecret(ctx context.Context, secretName string) error {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: systemNamespace}}
	if err := s.k8s.Delete(ctx, sec); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("delete kubeconfig secret %s: %w", secretName, err)
	}
	return nil
}

func (s *SecretClient) ensureNamespace(ctx context.Context, namespace string) error {
	var existing corev1.Namespace
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: namespace}, &existing); err != nil {
		if errors.IsNotFound(err) {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace, Labels: copyLabels(PodSecurityLabels)}}
			return s.k8s.Create(ctx, ns)
		}
		return err
	}
	if hasLabels(existing.Labels, PodSecurityLabels) {
		return nil
	}
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	for k, v := range PodSecurityLabels {
		existing.Labels[k] = v
	}
	if err := s.k8s.Update(ctx, &existing); err != nil {
		return fmt.Errorf("label namespace %s for pod security: %w", namespace, err)
	}
	return nil
}

func hasLabels(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func copyLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
