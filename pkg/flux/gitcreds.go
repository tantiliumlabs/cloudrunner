package flux

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// EnsureGitSecret creates or updates the Secret Flux's own GitRepository CRs
// (created separately, referencing this same name/namespace) use to
// authenticate to a git remote. Lives in Namespace (flux-system) inside the
// target cluster described by restConfig.
//
// data's shape must match what Flux's source-controller expects for the
// GitRepository's own URL scheme -- callers own picking the right one for
// their own GitRepository, this function is deliberately auth-scheme-
// agnostic:
//   - an ssh:// remote wants "identity" (the private key) + "known_hosts"
//     (confirmed live: Flux fails closed with "invalid 'ssh' auth option:
//     'identity' is required" against any other key name -- it verifies the
//     git host's key rather than skipping verification, see
//     GithubKnownHosts)
//   - an https:// remote wants "username"+"password" (a PAT) or
//     "bearerToken"
func EnsureGitSecret(ctx context.Context, restConfig *rest.Config, secretName string, data map[string][]byte) error {
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("build clientset: %w", err)
	}

	secrets := clientset.CoreV1().Secrets(Namespace)
	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: Namespace,
			Labels: map[string]string{
				"kubeopera.io/managed-by": "kubeopera-flux-bootstrap",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}

	existing, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, desired, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("create secret %s/%s: %w", Namespace, secretName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get secret %s/%s: %w", Namespace, secretName, err)
	}

	existing.Data = desired.Data
	if _, err := secrets.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update secret %s/%s: %w", Namespace, secretName, err)
	}
	return nil
}
