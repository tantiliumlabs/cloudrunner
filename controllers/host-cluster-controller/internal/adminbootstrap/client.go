// Package adminbootstrap creates (or updates) the platform's initial
// super-admin account on a target cluster, once its "apps" Kustomization is
// Ready (Phase 17, Stage 3). Reaches authapi's own internal endpoint via
// the Kubernetes API's service-proxy subresource -- no port-forward, no
// public exposure needed, the same technique Stage 2c's sealed-secrets
// cert fetch already uses (see gitops/fluxcd/tools/scaffold-runner).
package adminbootstrap

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// authapiNamespace/authapiServiceName/authapiPort/authapiSecretName match
// this platform's own real, unchanged deployment convention (see
// gitops/fluxcd/apps/auth-service/base/) -- the generated GitOps tree
// copies that base verbatim, so these values hold for every environment,
// not just one hand-built cluster.
const (
	authapiNamespace   = "kubeopera-core"
	authapiServiceName = "authapi"
	authapiPort        = "80"
	authapiSecretName  = "authapi-secrets"
)

// GenerateAndBootstrap generates a random password, calls authapi's
// internal bootstrap endpoint on the target cluster to create/update the
// super-admin account, then writes the password into a Secret on the HOST
// cluster (via hostClient, in kubeopera-system) so an operator can retrieve
// it later. Returns the host-side Secret's name.
//
// Callers must only invoke this once per HostCluster (guard on
// status.adminPasswordSecretRef being empty, matching how the tracked
// annotations elsewhere in this controller gate their own one-time
// operations) -- the account-creation call below is a real upsert against
// live state, so calling this a second time would silently rotate the
// account's real password to a second, different generated value with
// nothing left pointing at the first one.
func GenerateAndBootstrap(ctx context.Context, targetClientset *kubernetes.Clientset, hostClient client.Client, hostNamespace, clusterID, email, username string) (string, error) {
	password, err := randomPassword(24)
	if err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}

	apiKey, err := readInternalAPIKey(ctx, targetClientset)
	if err != nil {
		return "", fmt.Errorf("read authapi internal API key: %w", err)
	}

	if err := postBootstrap(ctx, targetClientset, apiKey, email, username, password); err != nil {
		return "", fmt.Errorf("call bootstrap endpoint: %w", err)
	}

	secretName := fmt.Sprintf("hostcluster-%s-admin-password", clusterID)
	if err := storePassword(ctx, hostClient, hostNamespace, secretName, password); err != nil {
		return "", fmt.Errorf("store generated password: %w", err)
	}
	return secretName, nil
}

func readInternalAPIKey(ctx context.Context, targetClientset *kubernetes.Clientset) (string, error) {
	secret, err := targetClientset.CoreV1().Secrets(authapiNamespace).Get(ctx, authapiSecretName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	key, ok := secret.Data["INTERNAL_API_KEY"]
	if !ok {
		return "", fmt.Errorf("%s/%s has no INTERNAL_API_KEY key", authapiNamespace, authapiSecretName)
	}
	return string(key), nil
}

func postBootstrap(ctx context.Context, targetClientset *kubernetes.Clientset, apiKey, email, username, password string) error {
	body, err := json.Marshal(map[string]string{
		"email":    email,
		"username": username,
		"password": password,
	})
	if err != nil {
		return err
	}

	result := targetClientset.CoreV1().RESTClient().Post().
		Namespace(authapiNamespace).
		Resource("services").
		Name(fmt.Sprintf("%s:%s", authapiServiceName, authapiPort)).
		SubResource("proxy").
		Suffix("/internal/bootstrap/super-admin").
		SetHeader("Content-Type", "application/json").
		SetHeader("X-Api-Key", apiKey).
		Body(body).
		Do(ctx)
	return result.Error()
}

func storePassword(ctx context.Context, hostClient client.Client, namespace, secretName, password string) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: namespace,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "host-cluster-controller"},
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"password": password},
	}
	return hostClient.Create(ctx, secret)
}

func randomPassword(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
