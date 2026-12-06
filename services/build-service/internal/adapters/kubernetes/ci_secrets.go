package kubernetes

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// CISecrets manages the Secrets engine=argo pipeline pods mount, in the
// same host namespace (kubeopera-builds) as the Kaniko Jobs and Argo
// itself. Two kinds, alongside the existing git-creds-build-* /
// git-creds-config-* ones (see rbac.yaml):
//
//   - git-creds-pipeline-<pipelineID>: the pipeline's repository token,
//     persistent, labeled with its tenant;
//   - ci-run-<runID>: the run's callback token, deleted when the run ends.
type CISecrets struct {
	clientset kubernetes.Interface
}

func NewCISecrets(clientset kubernetes.Interface) *CISecrets {
	return &CISecrets{clientset: clientset}
}

const tenantLabel = "kubeopera.io/tenant-id"

func pipelineGitSecretName(pipelineID string) string { return "git-creds-pipeline-" + pipelineID }
func runTokenSecretName(runID string) string         { return "ci-run-" + runID }

func (c *CISecrets) upsert(ctx context.Context, secret *corev1.Secret) error {
	secrets := c.clientset.CoreV1().Secrets(buildNamespace)
	_, err := secrets.Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	return err
}

func (c *CISecrets) EnsurePipelineGitSecret(ctx context.Context, tenantID, pipelineID, gitToken string) error {
	err := c.upsert(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pipelineGitSecretName(pipelineID),
			Namespace: buildNamespace,
			Labels: map[string]string{
				tenantLabel:                 tenantID,
				"app.kubernetes.io/part-of": "kubeopera-ci",
				"kubeopera.io/pipeline-id":  pipelineID,
			},
		},
		StringData: map[string]string{"GIT_TOKEN": gitToken},
		Type:       corev1.SecretTypeOpaque,
	})
	if err != nil {
		return fmt.Errorf("store pipeline git credentials: %w", err)
	}
	return nil
}

func (c *CISecrets) PipelineGitSecret(ctx context.Context, tenantID, pipelineID string) (string, string, error) {
	name := pipelineGitSecretName(pipelineID)
	secret, err := c.clientset.CoreV1().Secrets(buildNamespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	// Defense in depth: a pipeline's token is only ever used for that
	// pipeline's own tenant.
	if secret.Labels[tenantLabel] != tenantID {
		return "", "", nil
	}
	return name, string(secret.Data["GIT_TOKEN"]), nil
}

func (c *CISecrets) DeletePipelineGitSecret(ctx context.Context, pipelineID string) error {
	err := c.clientset.CoreV1().Secrets(buildNamespace).Delete(ctx, pipelineGitSecretName(pipelineID), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (c *CISecrets) CreateRunTokenSecret(ctx context.Context, runID, token string) (string, error) {
	name := runTokenSecretName(runID)
	err := c.upsert(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: buildNamespace,
			Labels: map[string]string{
				"app.kubernetes.io/part-of": "kubeopera-ci",
				"kubeopera.io/run-id":       runID,
			},
		},
		StringData: map[string]string{"token": token},
		Type:       corev1.SecretTypeOpaque,
	})
	if err != nil {
		return "", fmt.Errorf("store run token: %w", err)
	}
	return name, nil
}

func (c *CISecrets) DeleteRunTokenSecret(ctx context.Context, runID string) error {
	err := c.clientset.CoreV1().Secrets(buildNamespace).Delete(ctx, runTokenSecretName(runID), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
