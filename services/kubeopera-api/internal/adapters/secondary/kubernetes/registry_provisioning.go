package kubernetes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DefaultSelfHostedRegistryHost is a placeholder. Every installation sets its
// own registry through CLUSTER_REGISTRY_HOST.
const DefaultSelfHostedRegistryHost = "registry.example.com:5000"

// selfHostedRegistryHost is KubeOpera's own self-hosted OCI registry (see
// the platform plan's "Revised Phase 9"). Must match build-service's
// CLUSTER_REGISTRY_HOST exactly -- a build's ImageRef is computed in
// build-service, but whether an app's Image came from THIS registry (as
// opposed to a tenant-supplied external one, Stage 8) is decided here.
// Set once at startup from CLUSTER_REGISTRY_HOST via SetSelfHostedRegistryHost.
var selfHostedRegistryHost = DefaultSelfHostedRegistryHost

// SetSelfHostedRegistryHost replaces the registry host (host:port). Blank
// keeps the current value. Call it before serving.
func SetSelfHostedRegistryHost(host string) {
	if host = strings.TrimSpace(host); host != "" {
		selfHostedRegistryHost = strings.TrimSuffix(host, "/")
	}
}

// buildNamespace is the same dedicated host-cluster namespace
// build-service's own Kaniko Jobs run in -- the per-tenant push secret
// must live there since that's the only place a Kaniko pod ever looks for
// its docker-config volume. The central pull-secret copy (see
// copySelfHostedRegistryPullSecret) is stored here too, purely as a
// convenient, already-RBAC'd shared location -- kubeopera-builds has no
// other significance to kubeopera-api itself.
const buildNamespace = "kubeopera-builds"

func registryPushSecretName(tenantID string) string {
	return "tenant-" + tenantID + "-registry-push"
}

func registryCentralPullSecretName(tenantID string) string {
	return "tenant-" + tenantID + "-registry-pull"
}

// EnsureTenantRegistryCredentials provisions (idempotently) a tenant's
// self-hosted-registry push and pull credentials via auth-service, and --
// only on the first-ever call for that tenant, when the plaintext is
// actually returned -- creates the two secrets that are ever going to
// hold it: a push secret in kubeopera-builds (Kaniko's own docker-config
// volume, per-tenant since Stage 3) and a CENTRAL pull secret, also in
// kubeopera-builds. The central pull secret exists because the plaintext
// is only available once: a tenant's SECOND app (and every one after)
// still needs its OWN per-app pull secret copy (see
// copySelfHostedRegistryPullSecret, mirroring Stage 8.5's per-app-
// namespace pattern in app-controller) without ever re-fetching
// plaintext from auth-service -- copying an already-stored Secret's data
// needs no credential material, just the RBAC this service already has.
func (c *CRClient) EnsureTenantRegistryCredentials(ctx context.Context, tenantID string) error {
	if c.cfg.AuthServiceBaseURL == "" || c.cfg.AuthServiceInternalAPIKey == "" {
		return fmt.Errorf("auth-service base URL / internal API key not configured")
	}

	url := fmt.Sprintf("%s/internal/registry-credentials/%s", strings.TrimRight(c.cfg.AuthServiceBaseURL, "/"), tenantID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(nil))
	if err != nil {
		return fmt.Errorf("build registry-credentials request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.cfg.AuthServiceInternalAPIKey)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("provision registry credentials for tenant %s: %w", tenantID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("provision registry credentials for tenant %s: auth-service returned %d", tenantID, resp.StatusCode)
	}

	var result struct {
		AlreadyExisted bool   `json:"already_existed"`
		PushUsername   string `json:"push_username"`
		PushPassword   string `json:"push_password"`
		PullUsername   string `json:"pull_username"`
		PullPassword   string `json:"pull_password"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("decode registry-credentials response for tenant %s: %w", tenantID, err)
	}
	if result.AlreadyExisted {
		return nil // both secrets already exist from the first-ever call
	}

	pushSecretJSON, err := buildDockerConfigJSON(selfHostedRegistryHost, result.PushUsername, result.PushPassword)
	if err != nil {
		return fmt.Errorf("build push docker config for tenant %s: %w", tenantID, err)
	}
	if err := c.ensureRegistrySecret(ctx, buildNamespace, registryPushSecretName(tenantID), pushSecretJSON); err != nil {
		return fmt.Errorf("store push secret for tenant %s: %w", tenantID, err)
	}

	pullSecretJSON, err := buildDockerConfigJSON(selfHostedRegistryHost, result.PullUsername, result.PullPassword)
	if err != nil {
		return fmt.Errorf("build pull docker config for tenant %s: %w", tenantID, err)
	}
	if err := c.ensureRegistrySecret(ctx, buildNamespace, registryCentralPullSecretName(tenantID), pullSecretJSON); err != nil {
		return fmt.Errorf("store central pull secret for tenant %s: %w", tenantID, err)
	}

	return nil
}

// copySelfHostedRegistryPullSecret copies the tenant's central pull-secret
// data (see EnsureTenantRegistryCredentials) into a new Secret in the
// app's own host-cluster namespace, named destSecretName -- mirroring
// exactly what appToCRSpec/app-controller's Stage 8.5 already expect for
// any registry secret (a same-named Secret in the app's own namespace,
// later copied into the tenant vCluster by app-controller unchanged). No
// credential material is fetched from auth-service again; this only ever
// reads already-stored (opaque, already-base64) Secret data and rewrites
// it under a new name, which this service's existing RBAC (cluster-wide
// get/create/update on secrets) already covers.
// copyAppPullSecret gives a new app its own copy of the pull secret another
// app's CR refers to, returning the copy's name. Empty when that app has none,
// which is the case for a public image.
func (c *CRClient) copyAppPullSecret(ctx context.Context, sourceNamespace, sourceApp, destNamespace, destSecretName string) (string, error) {
	cr, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(sourceNamespace).Get(ctx, sourceApp, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get KubeOperaApp %s: %w", sourceApp, err)
	}
	secretName, _, _ := unstructured.NestedString(cr.Object, "spec", "registry", "secretRef")
	if secretName == "" {
		return "", nil
	}
	secret, err := c.dynamic.Resource(secretGVR).Namespace(sourceNamespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get pull secret %s: %w", secretName, err)
	}
	encoded, _, _ := unstructured.NestedString(secret.Object, "data", ".dockerconfigjson")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return "", fmt.Errorf("pull secret %s has no usable .dockerconfigjson", secretName)
	}
	if err := c.ensureRegistrySecret(ctx, destNamespace, destSecretName, decoded); err != nil {
		return "", fmt.Errorf("copy pull secret into %s/%s: %w", destNamespace, destSecretName, err)
	}
	return destSecretName, nil
}

func (c *CRClient) copySelfHostedRegistryPullSecret(ctx context.Context, appNamespace, tenantID, destSecretName string) error {
	central, err := c.dynamic.Resource(secretGVR).Namespace(buildNamespace).Get(ctx, registryCentralPullSecretName(tenantID), metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("central pull secret for tenant %s not found -- EnsureTenantRegistryCredentials should have created it", tenantID)
		}
		return fmt.Errorf("get central pull secret for tenant %s: %w", tenantID, err)
	}

	data, found, err := unstructured.NestedStringMap(central.Object, "data")
	if err != nil || !found {
		return fmt.Errorf("central pull secret for tenant %s has no data", tenantID)
	}
	encoded, ok := data[".dockerconfigjson"]
	if !ok {
		return fmt.Errorf("central pull secret for tenant %s missing .dockerconfigjson key", tenantID)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("decode central pull secret for tenant %s: %w", tenantID, err)
	}

	if err := c.ensureRegistrySecret(ctx, appNamespace, destSecretName, decoded); err != nil {
		return fmt.Errorf("copy pull secret into %s/%s: %w", appNamespace, destSecretName, err)
	}
	return nil
}
