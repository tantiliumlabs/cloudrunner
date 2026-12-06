package kube

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const systemNamespace = "kubeopera-system"

// SecretClient manages the host-cluster-side Secrets this controller reads
// and writes: the admin-supplied kubeconfig for a connected cluster (read
// only, provisioned by kubeopera-api ahead of CR creation), the git
// credentials to seed into a target's freshly-bootstrapped Flux (read
// only, same provisioning story), and the confirmed-reachable kubeconfig
// this controller itself stores once ValidatingAccess succeeds.
type SecretClient struct {
	k8s client.Client
}

func NewSecretClient(k8s client.Client) *SecretClient {
	return &SecretClient{k8s: k8s}
}

// GetSourceKubeconfig reads the admin-supplied kubeconfig kubeopera-api
// stored ahead of CR creation, under key "kubeconfig".
func (s *SecretClient) GetSourceKubeconfig(ctx context.Context, secretName string) ([]byte, error) {
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: systemNamespace}, &secret); err != nil {
		return nil, fmt.Errorf("get kubeconfig secret %s/%s: %w", systemNamespace, secretName, err)
	}
	kubeconfig, ok := secret.Data["kubeconfig"]
	if !ok || len(kubeconfig) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", systemNamespace, secretName)
	}
	return kubeconfig, nil
}

// GetGitCredentialData reads back the *entire* Data map of a git-credentials
// Secret kubeopera-api provisioned ahead of CR creation, and returns it
// as-is for EnsureGitSecret to write into the target's flux-system
// namespace verbatim. Deliberately shape-agnostic (unlike tenant-
// controller's own GetGitCredentials, which assumes a single
// "ssh-privatekey" key): kubeopera-api decides the right shape for
// whichever GitOps repo this HostCluster points at (this platform's own
// gitops-iac authenticates via HTTPS username+password, not SSH -- see the
// live-confirmed keys on the real flux-system/flux-system Secret) and this
// controller just faithfully copies whatever it finds.
func (s *SecretClient) GetGitCredentialData(ctx context.Context, secretName string) (map[string][]byte, error) {
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, types.NamespacedName{Name: secretName, Namespace: systemNamespace}, &secret); err != nil {
		return nil, fmt.Errorf("get git credentials secret %s/%s: %w", systemNamespace, secretName, err)
	}
	if len(secret.Data) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no data", systemNamespace, secretName)
	}
	return secret.Data, nil
}

// StoreKubeconfig persists a connected cluster's kubeconfig in a Secret in
// kubeopera-system, named "hostcluster-{clusterID}-kubeconfig". Unlike
// tenant-controller's equivalent (which rewrites a vCluster's kubeconfig
// server: field to an in-cluster short-DNS form, since a vCluster is
// always reachable from inside the host cluster's own network), a
// connected external cluster has no such guarantee -- its server: field
// must stay whatever the admin's cluster actually exposes, so this stores
// the kubeconfig close to as-supplied, unmodified. Returns the Secret name.
func (s *SecretClient) StoreKubeconfig(ctx context.Context, clusterID string, kubeconfig []byte) (string, error) {
	secretName := fmt.Sprintf("hostcluster-%s-kubeconfig", clusterID)
	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: systemNamespace,
			Labels: map[string]string{
				"kubeopera.io/host-cluster-id": clusterID,
				"kubeopera.io/managed-by":      "host-cluster-controller",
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
// BootstrappingFlux/InstallingKubeOpera phases need it again on every
// requeue, not just the reconcile that first confirmed reachability).
func (s *SecretClient) GetStoredKubeconfig(ctx context.Context, clusterID string) ([]byte, error) {
	secretName := fmt.Sprintf("hostcluster-%s-kubeconfig", clusterID)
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

// DeleteKubeconfigSecret removes the hostcluster-{clusterID}-kubeconfig
// Secret from kubeopera-system. No-op (not an error) if already absent.
func (s *SecretClient) DeleteKubeconfigSecret(ctx context.Context, clusterID string) error {
	secretName := fmt.Sprintf("hostcluster-%s-kubeconfig", clusterID)
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: systemNamespace}}
	if err := s.k8s.Delete(ctx, sec); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("delete kubeconfig secret %s: %w", secretName, err)
	}
	return nil
}
