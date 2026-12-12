package kubernetes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

var kubeOperaAppGVR = schema.GroupVersionResource{
	Group:    "kubeopera.io",
	Version:  "v1alpha1",
	Resource: "kubeoperaapps",
}

var tenantGVR = schema.GroupVersionResource{
	Group:    "kubeopera.io",
	Version:  "v1alpha1",
	Resource: "tenants",
}

var namespaceGVR = schema.GroupVersionResource{
	Group:    "",
	Version:  "v1",
	Resource: "namespaces",
}

var secretGVR = schema.GroupVersionResource{
	Group:    "",
	Version:  "v1",
	Resource: "secrets",
}

const cloudSpaceIDLabel = "kubeopera.io/cloudspace-id"

// TenantQuota mirrors tenant-controller's ResourceQuota (CPU/Memory as
// Kubernetes quantity strings, e.g. "4", "8Gi").
type TenantQuota struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// TenantSizing is a new environment's size: its control plane, and optionally
// a cap on what its apps may request plus what its own pods are allowed.
type TenantSizing struct {
	ControlPlane  TenantQuota
	AppQuota      *TenantQuota
	SystemReserve *TenantQuota
}

// TenantSummary is the subset of a Tenant CR's spec/status the API surfaces
// to callers polling for vCluster provisioning progress.
type TenantSummary struct {
	// Name is spec.tenantName -- the free-text name the caller typed at
	// creation (e.g. "my-cluster"), used for display and for the
	// create-then-poll match in the frontend's provisioning modal. It is
	// NOT the Kubernetes object's own name (sanitizeTenantName prefixes
	// and slugifies it, e.g. "cs-59594926-my-cluster") and must never be
	// used to Get/Delete a specific CR -- use CRName for that.
	Name              string `json:"name"`
	CRName            string `json:"cr_name"`
	CloudSpaceID      string `json:"cloud_space_id"`
	Phase             string `json:"phase"`
	VClusterName      string `json:"vcluster_name,omitempty"`
	Namespace         string `json:"namespace,omitempty"`
	KubeconfigSecret  string `json:"kubeconfig_secret,omitempty"`
	Message           string `json:"message,omitempty"`
	CreationTimestamp string `json:"creation_timestamp,omitempty"`
	// ControlPlane is the vCluster's own size. AppQuota caps what its apps
	// may request (absent: no cap), and SystemReserve is what its own pods
	// (Flux, KEDA, DNS) are allowed on top.
	ControlPlane  *TenantQuota `json:"control_plane,omitempty"`
	AppQuota      *TenantQuota `json:"app_quota,omitempty"`
	SystemReserve *TenantQuota `json:"system_reserve,omitempty"`
}

type CRClient struct {
	dynamic dynamic.Interface
	cfg     *config.Config
}

func NewCRClient(cfg *config.Config) (*CRClient, error) {
	restCfg, err := rest.InClusterConfig()
	if err != nil {
		// Fall back to kubeconfig for local development
		loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
		restCfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, nil).ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("build kubeconfig: %w", err)
		}
	}

	dynClient, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}

	return &CRClient{dynamic: dynClient, cfg: cfg}, nil
}

// ensureNamespace creates the host-cluster namespace a KubeOperaApp CR is
// about to be placed in, if it doesn't already exist. Each app gets its own
// namespace (app.Namespace == app name, set at creation) both here and
// inside the tenant vCluster (see appToCRSpec's flux.targetNamespace) --
// live-verified this was a real gap: CreateKubeOperaApp's Create call
// failed outright with "namespaces \"<app>\" not found" since nothing else
// in the reconcile path provisions it.
func (c *CRClient) ensureNamespace(ctx context.Context, ns string) error {
	_, err := c.dynamic.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get namespace %s: %w", ns, err)
	}

	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata": map[string]interface{}{
				"name": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
				},
			},
		},
	}
	_, err = c.dynamic.Resource(namespaceGVR).Create(ctx, obj, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create namespace %s: %w", ns, err)
	}
	return nil
}

// ensureRegistrySecret creates or updates a kubernetes.io/dockerconfigjson
// Secret holding private-registry credentials, in the same host-cluster
// namespace ensureNamespace already provisions for the CR itself. Unlike
// ensureNamespace this updates (not just creates) if the secret already
// exists, since a retried CreateApp request could supply different
// credentials than an earlier partial attempt. This Secret's NAME (never
// its contents) is what appToCRSpec references -- the actual credential
// material never reaches the git-committed manifests app-controller pushes.
func (c *CRClient) ensureRegistrySecret(ctx context.Context, ns, secretName string, dockerConfigJSON []byte) error {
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
			"type": "kubernetes.io/dockerconfigjson",
			"stringData": map[string]interface{}{
				".dockerconfigjson": string(dockerConfigJSON),
			},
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

// buildDockerConfigJSON produces the .dockerconfigjson value a
// kubernetes.io/dockerconfigjson Secret needs -- the standard docker
// client config format kubelet reads to authenticate an image pull.
func buildDockerConfigJSON(registry, username, password string) ([]byte, error) {
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	cfg := map[string]interface{}{
		"auths": map[string]interface{}{
			registry: map[string]interface{}{
				"username": username,
				"password": password,
				"auth":     auth,
			},
		},
	}
	return json.Marshal(cfg)
}

func (c *CRClient) CreateKubeOperaApp(ctx context.Context, app *models.App, registry *ports.RegistryCredentials) error {
	ns := app.Namespace
	if ns == "" {
		ns = c.cfg.FluxTargetNamespace
	}

	// Before anything is written into the namespace: when another app holds
	// the name, its namespace and pull secrets must stay as they are.
	if err := c.CheckAppNameFree(ctx, app); err != nil {
		return err
	}

	if err := c.ensureNamespace(ctx, ns); err != nil {
		return fmt.Errorf("ensure namespace for %s: %w", app.Name, err)
	}

	var registrySecretName string
	if registry != nil && registry.CopyFromApp != "" {
		copied, err := c.copyAppPullSecret(ctx, registry.CopyFromNamespace, registry.CopyFromApp, ns, fmt.Sprintf("%s-registry-creds", app.Name))
		if err != nil {
			return fmt.Errorf("copy pull secret for %s from %s: %w", app.Name, registry.CopyFromApp, err)
		}
		registrySecretName, registry = copied, nil
	}
	if registrySecretName != "" {
		// Copied above.
	} else if registry != nil {
		registrySecretName = fmt.Sprintf("%s-registry-creds", app.Name)
		dockerConfigJSON, err := buildDockerConfigJSON(registry.Registry, registry.Username, registry.Password)
		if err != nil {
			return fmt.Errorf("build docker config for %s: %w", app.Name, err)
		}
		if err := c.ensureRegistrySecret(ctx, ns, registrySecretName, dockerConfigJSON); err != nil {
			return fmt.Errorf("ensure registry secret for %s: %w", app.Name, err)
		}
	} else if strings.HasPrefix(app.Image, selfHostedRegistryHost+"/") {
		// A Kaniko-built image, not a tenant-supplied external registry
		// (Stage 8 above) -- needs the SAME registry.secretRef wiring,
		// just sourced from this tenant's own self-hosted-registry pull
		// credential instead. EnsureTenantRegistryCredentials is
		// idempotent (a no-op past the tenant's first-ever call, most of
		// the time), but is called here too -- not just from
		// BuildHandler.CreateBuild -- so a CreateApp reached any other
		// way (direct API use, a retried request) still self-heals.
		if err := c.EnsureTenantRegistryCredentials(ctx, app.TenantID); err != nil {
			return fmt.Errorf("ensure registry credentials for %s: %w", app.Name, err)
		}
		registrySecretName = fmt.Sprintf("%s-registry-pull", app.Name)
		if err := c.copySelfHostedRegistryPullSecret(ctx, ns, app.TenantID, registrySecretName); err != nil {
			return fmt.Errorf("copy registry pull secret for %s: %w", app.Name, err)
		}
	}

	cr := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "kubeopera.io/v1alpha1",
			"kind":       "KubeOperaApp",
			"metadata": map[string]interface{}{
				"name":      app.Name,
				"namespace": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
					"kubeopera.io/app-id":          app.ID,
				},
			},
			"spec": appToCRSpec(app, c.cfg, registrySecretName),
		},
	}

	created, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Create(ctx, cr, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create KubeOperaApp CR for %s: %w", app.Name, err)
	}
	// After the CR, which owns it. app-controller waits for the Secret it
	// unseals into, so the order doesn't race the first reconcile.
	if err := c.syncEnvSealedSecret(ctx, ns, app, created); err != nil {
		return fmt.Errorf("sync secret variables for %s: %w", app.Name, err)
	}
	return nil
}

// CheckAppNameFree reports ports.ErrAppNameTaken when a CR with this app's
// name already exists in its namespace and belongs to a different app.
func (c *CRClient) CheckAppNameFree(ctx context.Context, app *models.App) error {
	ns := app.Namespace
	if ns == "" {
		ns = c.cfg.FluxTargetNamespace
	}
	existing, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Get(ctx, app.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get KubeOperaApp CR for %s: %w", app.Name, err)
	}
	if !ownedBy(existing, app.ID) {
		return fmt.Errorf("KubeOperaApp CR %s/%s: %w", ns, app.Name, ports.ErrAppNameTaken)
	}
	return nil
}

// ownedBy reports whether cr belongs to the app with this ID. A CR without
// the app-id label predates it and is treated as the caller's, as is any CR
// when the caller doesn't know its app's ID.
func ownedBy(cr *unstructured.Unstructured, appID string) bool {
	owner := cr.GetLabels()[labelAppID]
	return owner == "" || appID == "" || owner == appID
}

// UpdateKubeOperaApp re-derives spec.schema from the app's current state
// and writes it back -- this is what makes a post-creation config edit
// (PUT /apps/{id}/config, etc.) actually reach the vCluster/Flux, since
// CreateKubeOperaApp only ever runs once. Fetches first rather than
// blind-patching so the update carries the CR's current resourceVersion,
// as a plain Update() requires.
func (c *CRClient) UpdateKubeOperaApp(ctx context.Context, app *models.App) error {
	ns := app.Namespace
	if ns == "" {
		ns = c.cfg.FluxTargetNamespace
	}

	existing, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Get(ctx, app.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Self-heal rather than fail: an app can end up alive and running
		// with no CR (its CR deleted independently of DeleteApp, e.g. a
		// manual kubectl delete, or predating GitOps management entirely)
		// -- confirmed live: a real, healthy app 500'd on every config
		// edit with "kubeoperaapps.kubeopera.io ... not found". Recreating
		// the CR from the app's current known state adopts it back into
		// GitOps management so this and every future edit actually reach
		// the cluster, instead of leaving it permanently uneditable.
		return c.CreateKubeOperaApp(ctx, app, nil)
	}
	if err != nil {
		return fmt.Errorf("get KubeOperaApp CR for %s: %w", app.Name, err)
	}
	if !ownedBy(existing, app.ID) {
		return fmt.Errorf("update KubeOperaApp CR %s/%s: %w", ns, app.Name, ports.ErrAppNameTaken)
	}

	// Preserve any existing registry secretRef -- this endpoint doesn't
	// (yet) support changing registry credentials post-creation, so
	// re-deriving the spec from scratch on every update must not silently
	// wipe a previously-configured private image's imagePullSecrets/
	// registry.secretRef just because an unrelated field changed.
	existingRegistrySecretRef, _, _ := unstructured.NestedString(existing.Object, "spec", "registry", "secretRef")

	// An app created from a public image and later moved onto the tenant's
	// self-hosted registry (a CI/CD pipeline deploying its first Kaniko
	// build, or a rollback across that boundary) never had a pull secret
	// provisioned -- CreateKubeOperaApp only does that at birth. Provision
	// it now, exactly as CreateKubeOperaApp would have, or the new pods
	// would sit in ImagePullBackOff.
	if existingRegistrySecretRef == "" && strings.HasPrefix(app.Image, selfHostedRegistryHost+"/") {
		if err := c.EnsureTenantRegistryCredentials(ctx, app.TenantID); err != nil {
			return fmt.Errorf("ensure registry credentials for %s: %w", app.Name, err)
		}
		existingRegistrySecretRef = fmt.Sprintf("%s-registry-pull", app.Name)
		if err := c.copySelfHostedRegistryPullSecret(ctx, ns, app.TenantID, existingRegistrySecretRef); err != nil {
			return fmt.Errorf("copy registry pull secret for %s: %w", app.Name, err)
		}
	}

	// Set directly rather than via unstructured.SetNestedMap: that helper
	// deep-validates every value is one of the strict unstructured-safe
	// types (map[string]interface{}, []interface{}, string, int64,
	// float64, bool, nil) and errors on the map[string]string/[]string
	// values appToCRSpec uses (e.g. resource requests/limits, ingress TLS
	// hosts) -- CreateKubeOperaApp above already proves a plain object
	// literal assignment works fine, since the dynamic client marshals to
	// JSON at the HTTP layer rather than deep-validating Go types.
	existing.Object["spec"] = appToCRSpec(app, c.cfg, existingRegistrySecretRef)

	// Secrets first: the CR update below is what makes app-controller
	// look, and it waits until the Secret has the new revision.
	if err := c.syncEnvSealedSecret(ctx, ns, app, existing); err != nil {
		return fmt.Errorf("sync secret variables for %s: %w", app.Name, err)
	}
	_, err = c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Update(ctx, existing, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("update KubeOperaApp CR for %s: %w", app.Name, err)
	}
	return nil
}

// DeleteKubeOperaApp deletes the CR so app-controller/Flux stop managing
// this app. Not-found is treated as success -- idempotent for a caller that
// retries, and expected for an app whose CR creation failed at birth (see
// AppService.CreateApp's non-fatal crClient error path), which otherwise
// would have no CR to delete at all.
func (c *CRClient) DeleteKubeOperaApp(ctx context.Context, name, namespace, appID string) error {
	ns := namespace
	if ns == "" {
		ns = c.cfg.FluxTargetNamespace
	}
	// Another app's CR under the same name: this app never got one, so
	// there's nothing of its own to delete, and the other app's CR and
	// namespace must survive.
	existing, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get KubeOperaApp CR for %s: %w", name, err)
	}
	if err == nil && !ownedBy(existing, appID) {
		return nil
	}
	err = c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete KubeOperaApp CR for %s: %w", name, err)
	}
	return c.deleteAppNamespace(ctx, ns, name)
}

// deleteAppNamespace removes the host namespace ensureNamespace made for an app,
// along with what's left in it, such as the copy of its registry pull secret. The
// CR's finalizer still runs: a terminating namespace waits for it. Only a namespace
// named for the app, made by us and holding no other app is touched, because
// without a namespace on the app they all share FluxTargetNamespace.
func (c *CRClient) deleteAppNamespace(ctx context.Context, ns, appName string) error {
	if ns != appName {
		return nil
	}
	namespace, err := c.dynamic.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get namespace %s: %w", ns, err)
	}
	if namespace.GetLabels()["app.kubernetes.io/managed-by"] != "kubeopera" {
		return nil
	}
	apps, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list KubeOperaApps in %s: %w", ns, err)
	}
	for i := range apps.Items {
		if apps.Items[i].GetName() != appName {
			return nil
		}
	}
	err = c.dynamic.Resource(namespaceGVR).Delete(ctx, ns, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete namespace %s: %w", ns, err)
	}
	return nil
}

func (c *CRClient) GetKubeOperaAppStatus(ctx context.Context, name, namespace, appID string) (*ports.KubeOperaAppStatus, error) {
	cr, err := c.dynamic.Resource(kubeOperaAppGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get KubeOperaApp %s/%s: %w", namespace, name, err)
	}
	if !ownedBy(cr, appID) {
		return nil, fmt.Errorf("get KubeOperaApp %s/%s: %w", namespace, name, ports.ErrAppNameTaken)
	}
	phase, _, _ := unstructured.NestedString(cr.Object, "status", "phase")
	message, _, _ := unstructured.NestedString(cr.Object, "status", "message")
	gitPath, _, _ := unstructured.NestedString(cr.Object, "status", "gitPath")
	observedGeneration, _, _ := unstructured.NestedInt64(cr.Object, "status", "observedGeneration")
	image, _, _ := unstructured.NestedString(cr.Object, "status", "image")
	var specImage string
	if containers, ok, _ := unstructured.NestedSlice(cr.Object, "spec", "schema", "app", "containers"); ok && len(containers) > 0 {
		if c0, ok := containers[0].(map[string]interface{}); ok {
			specImage, _ = c0["image"].(string)
		}
	}
	return &ports.KubeOperaAppStatus{
		Phase:              phase,
		Message:            message,
		GitPath:            gitPath,
		Generation:         cr.GetGeneration(),
		ObservedGeneration: observedGeneration,
		SpecImage:          specImage,
		Image:              image,
	}, nil
}

// CreateTenant creates a Tenant CR, which tenant-controller reconciles into a
// real vCluster (Helm install, readiness wait, kubeconfig extraction) scoped
// to the given CloudSpace. Provisioning is asynchronous — see
// ListTenantsByCloudSpace for polling status.
func (c *CRClient) CreateTenant(ctx context.Context, userID, tenantName, cloudSpaceID string, quota TenantQuota) (*TenantSummary, error) {
	return c.CreateSizedTenant(ctx, userID, tenantName, cloudSpaceID, TenantSizing{ControlPlane: quota})
}

// CreateSizedTenant creates a Tenant CR with a control-plane size and, when
// sizing.AppQuota is set, a cap on what its apps may request.
func (c *CRClient) CreateSizedTenant(ctx context.Context, userID, tenantName, cloudSpaceID string, sizing TenantSizing) (*TenantSummary, error) {
	ns := c.cfg.TenantNamespace
	name := sanitizeTenantName(cloudSpaceID, tenantName)
	quota := sizing.ControlPlane

	spec := map[string]interface{}{
		"userID":       userID,
		"tenantName":   tenantName,
		"cloudSpaceID": cloudSpaceID,
	}
	if quota.CPU != "" || quota.Memory != "" {
		spec["quota"] = quotaMap(quota)
	}
	if sizing.AppQuota != nil {
		spec["appQuota"] = quotaMap(*sizing.AppQuota)
		if sizing.SystemReserve != nil {
			spec["systemReserve"] = quotaMap(*sizing.SystemReserve)
		}
	}

	cr := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "kubeopera.io/v1alpha1",
			"kind":       "Tenant",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
					cloudSpaceIDLabel:              cloudSpaceID,
				},
			},
			"spec": spec,
		},
	}

	_, err := c.dynamic.Resource(tenantGVR).Namespace(ns).Create(ctx, cr, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create Tenant CR for cloudspace %s: %w", cloudSpaceID, err)
	}
	// Name is the raw tenantName (matches ListTenantsByCloudSpace's shape,
	// and what the provisioning modal's poll loop matches against), CRName
	// is the actual object identity Get/Delete/Kubeconfig need.
	summary := &TenantSummary{Name: tenantName, CRName: name, CloudSpaceID: cloudSpaceID, Phase: "Pending", AppQuota: sizing.AppQuota}
	if quota.CPU != "" || quota.Memory != "" {
		summary.ControlPlane = &quota
	}
	if sizing.AppQuota != nil {
		summary.SystemReserve = sizing.SystemReserve
	}
	return summary, nil
}

// SetAppQuota changes the cap on what an environment's apps may request, and
// its system reserve; tenant-controller then upgrades the vCluster once. Same
// ownership check as GetTenant.
func (c *CRClient) SetAppQuota(ctx context.Context, cloudSpaceID, name string, app, system TenantQuota) (*TenantSummary, error) {
	res := c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace)
	item, err := res.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if item.GetLabels()[cloudSpaceIDLabel] != cloudSpaceID {
		return nil, apierrors.NewNotFound(tenantGVR.GroupResource(), name)
	}
	if err := unstructured.SetNestedField(item.Object, quotaMap(app), "spec", "appQuota"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedField(item.Object, quotaMap(system), "spec", "systemReserve"); err != nil {
		return nil, err
	}
	updated, err := res.Update(ctx, item, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("update Tenant CR %s: %w", name, err)
	}
	summary := summaryFromUnstructured(*updated, cloudSpaceID)
	return &summary, nil
}

func quotaMap(q TenantQuota) map[string]interface{} {
	return map[string]interface{}{"cpu": q.CPU, "memory": q.Memory}
}

// nestedQuota reads a cpu/memory pair from the CR, nil when it's absent.
func nestedQuota(obj map[string]interface{}, field string) *TenantQuota {
	m, found, _ := unstructured.NestedStringMap(obj, "spec", field)
	if !found || (m["cpu"] == "" && m["memory"] == "") {
		return nil
	}
	return &TenantQuota{CPU: m["cpu"], Memory: m["memory"]}
}

// ListTenantsByCloudSpace lists the Tenant CRs (vClusters) provisioned for a
// given CloudSpace, with their current reconciliation status.
func (c *CRClient) ListTenantsByCloudSpace(ctx context.Context, cloudSpaceID string) ([]TenantSummary, error) {
	list, err := c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: cloudSpaceIDLabel + "=" + cloudSpaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("list tenants for cloudspace %s: %w", cloudSpaceID, err)
	}

	summaries := make([]TenantSummary, 0, len(list.Items))
	for _, item := range list.Items {
		summaries = append(summaries, summaryFromUnstructured(item, cloudSpaceID))
	}
	return summaries, nil
}

// ListAllTenants lists every CloudSpace's Tenant CRs (vClusters). Platform
// callers only: it has no ownership check, so never put it behind a tenant
// route.
func (c *CRClient) ListAllTenants(ctx context.Context) ([]TenantSummary, error) {
	list, err := c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	summaries := make([]TenantSummary, 0, len(list.Items))
	for _, item := range list.Items {
		summaries = append(summaries, summaryFromUnstructured(item, item.GetLabels()[cloudSpaceIDLabel]))
	}
	return summaries, nil
}

// GetTenant fetches a single Tenant CR's status, verifying it actually
// belongs to cloudSpaceID before returning it -- a caller who owns *a*
// CloudSpace shouldn't be able to read another CloudSpace's vCluster by
// guessing its name. Returns an apierrors.IsNotFound-compatible error for
// both "doesn't exist" and "exists but belongs to someone else", so the
// two cases aren't distinguishable to the caller.
func (c *CRClient) GetTenant(ctx context.Context, cloudSpaceID, name string) (*TenantSummary, error) {
	item, err := c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if item.GetLabels()[cloudSpaceIDLabel] != cloudSpaceID {
		return nil, apierrors.NewNotFound(tenantGVR.GroupResource(), name)
	}
	summary := summaryFromUnstructured(*item, cloudSpaceID)
	return &summary, nil
}

// DeleteTenant deletes the Tenant CR for cloudSpaceID/name, triggering
// tenant-controller's finalizer-driven cleanup (Helm uninstall, namespace
// teardown, kubeconfig secret removal) rather than just removing the CR.
// Deletion is asynchronous -- callers should keep polling List/Get until
// the CR is actually gone. Same ownership check as GetTenant.
func (c *CRClient) DeleteTenant(ctx context.Context, cloudSpaceID, name string) error {
	item, err := c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if item.GetLabels()[cloudSpaceIDLabel] != cloudSpaceID {
		return apierrors.NewNotFound(tenantGVR.GroupResource(), name)
	}
	return c.dynamic.Resource(tenantGVR).Namespace(c.cfg.TenantNamespace).Delete(ctx, name, metav1.DeleteOptions{})
}

func summaryFromUnstructured(item unstructured.Unstructured, cloudSpaceID string) TenantSummary {
	tenantName, _, _ := unstructured.NestedString(item.Object, "spec", "tenantName")
	phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
	vclusterName, _, _ := unstructured.NestedString(item.Object, "status", "vclusterName")
	namespace, _, _ := unstructured.NestedString(item.Object, "status", "namespace")
	kubeconfigSecret, _, _ := unstructured.NestedString(item.Object, "status", "kubeconfigSecret")
	message, _, _ := unstructured.NestedString(item.Object, "status", "message")
	if phase == "" {
		phase = "Pending"
	}
	if tenantName == "" {
		tenantName = item.GetName()
	}
	var creationTimestamp string
	if ts := item.GetCreationTimestamp(); !ts.IsZero() {
		creationTimestamp = ts.Time.UTC().Format(time.RFC3339)
	}
	return TenantSummary{
		Name:              tenantName,
		CRName:            item.GetName(),
		CloudSpaceID:      cloudSpaceID,
		Phase:             phase,
		VClusterName:      vclusterName,
		Namespace:         namespace,
		KubeconfigSecret:  kubeconfigSecret,
		Message:           message,
		CreationTimestamp: creationTimestamp,
		ControlPlane:      nestedQuota(item.Object, "quota"),
		AppQuota:          nestedQuota(item.Object, "appQuota"),
		SystemReserve:     nestedQuota(item.Object, "systemReserve"),
	}
}

// slugify lowercases s and replaces every run of non-alphanumeric
// characters with a single hyphen, trimming leading/trailing hyphens and
// capping length -- the shared building block for any DNS-1123-safe label
// derived from free-form user input (tenant names, cloudspace names, app
// names all go through this).
func slugify(s string, maxLen int, fallback string) string {
	return models.Slug(s, maxLen, fallback)
}

// sanitizeTenantName builds a DNS-1123-safe CR name from the CloudSpace ID
// and tenant name, since tenantName is free-form user input.
func sanitizeTenantName(cloudSpaceID, tenantName string) string {
	slug := slugify(tenantName, 30, "vcluster")
	shortCloudSpaceID := cloudSpaceID
	if len(shortCloudSpaceID) > 8 {
		shortCloudSpaceID = shortCloudSpaceID[:8]
	}
	return fmt.Sprintf("cs-%s-%s", shortCloudSpaceID, slug)
}

// IsPlatformDomain reports whether host is under the platform-provided
// apps domain (what DefaultAppDomain hands out). Anything else is a
// tenant's own custom domain, a paid plan feature. The apps zone sits
// inside the environment's DNS-01 zone, so external-dns and the wildcard
// issuer already cover it.
func IsPlatformDomain(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	suffix := models.AppsDomainSuffix
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

// defaultTLSIssuer matches the cert-manager ClusterIssuer already proven
// live for every other *.kubeopera.io host in this platform (DNS-01 via
// Route53).
const defaultTLSIssuer = "letsencrypt-prod-dns"

// defaultIngressClassName matches the cluster's only IngressClass (ingress-
// nginx), which is not registered as the cluster default -- confirmed live:
// an Ingress with no ingressClassName never got a status.loadBalancer
// address from ingress-nginx, so external-dns had nothing to point a DNS
// record at even though cert-manager (which doesn't require an IngressClass
// match) issued a certificate for it successfully.
const defaultIngressClassName = "nginx"

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// DefaultAppDomain computes <app>-<cloudspace-slug>.apps.kubeopera.io when
// the caller didn't supply a custom domain. Collision-safe across
// tenants since it's scoped by CloudSpace (app.Cluster carries the
// CloudSpace's display name/ID, the same value the wizard already sends
// as both a human label and the value shown in the UI) -- computed
// server-side rather than trusted from the client, so what's shown to
// the user and what's actually provisioned can never drift apart.
// Exported so AppHandler.GetDeployStatus can check reachability against
// the same host appToCRSpec put in the Ingress, without recomputing it a
// third way and risking drift between the two.
func DefaultAppDomain(app *models.App) string {
	return models.DefaultAppDomain(app)
}

// webAppSchema is the kubegenic schema for a web app: one container on its
// port, a Service and an Ingress on the app's host. This is every app
// created before kinds existed; TestWebCRSpecUnchanged pins its output.
func webAppSchema(app *models.App) map[string]interface{} {
	envVars := envVarsToSchema(app.Name, app.Configuration.EnvVars)
	containers := []map[string]interface{}{
		{
			"name":  app.Name,
			"image": app.Image,
			"ports": []map[string]interface{}{
				{"containerPort": app.Configuration.Port},
			},
			"resources": map[string]interface{}{
				"requests": map[string]string{
					"cpu":    app.Configuration.Resources.Requests.CPU,
					"memory": app.Configuration.Resources.Requests.Memory,
				},
				"limits": map[string]string{
					"cpu":    app.Configuration.Resources.Limits.CPU,
					"memory": app.Configuration.Resources.Limits.Memory,
				},
			},
		},
	}
	if len(envVars) > 0 {
		containers[0]["env"] = envVars
	}

	// Liveness/Readiness probes -- previously accepted by the API and
	// round-tripped through GetConfig/UpdateConfig but never reached the
	// generated manifest at all (confirmed: appToCRSpec never referenced
	// HealthChecks). An empty Path means "not configured", matching how a
	// fresh app has no probes today -- only wire a probe when a real path
	// is set, so this stays a no-op for existing apps that never touched
	// these fields. Probed on the app's own container port, since that's
	// the only port the container actually exposes.
	if path := app.Configuration.HealthChecks.Liveness.Path; path != "" {
		containers[0]["livenessProbe"] = map[string]interface{}{
			"httpGet": map[string]interface{}{
				"path": path,
				"port": app.Configuration.Port,
			},
			"initialDelaySeconds": app.Configuration.HealthChecks.Liveness.InitialDelay,
			"periodSeconds":       app.Configuration.HealthChecks.Liveness.Period,
		}
	}
	if path := app.Configuration.HealthChecks.Readiness.Path; path != "" {
		containers[0]["readinessProbe"] = map[string]interface{}{
			"httpGet": map[string]interface{}{
				"path": path,
				"port": app.Configuration.Port,
			},
			"initialDelaySeconds": app.Configuration.HealthChecks.Readiness.InitialDelay,
			"periodSeconds":       app.Configuration.HealthChecks.Readiness.Period,
		}
	}

	appSchema := map[string]interface{}{
		"app": map[string]interface{}{
			"name":       app.Name,
			"namespace":  app.Namespace,
			"type":       "api",
			"containers": containers,
			"service":    map[string]interface{}{"enabled": true},
			"autoscaling": map[string]interface{}{
				"enabled":     app.Configuration.Autoscaling.Enabled,
				"minReplicas": app.Configuration.Autoscaling.Min,
				"maxReplicas": app.Configuration.Autoscaling.Max,
				// Previously accepted by the API but never reached the
				// generated HorizontalPodAutoscaler at all, even though
				// the generator has always supported both (writeHPA,
				// generator.go ~1455-1474) -- same class of gap as the
				// probes above.
				"targetCPUUtilizationPercentage":    app.Configuration.Autoscaling.CPUTarget,
				"targetMemoryUtilizationPercentage": app.Configuration.Autoscaling.MemoryTarget,
			},
		},
	}

	host := app.Configuration.Domain
	if host == "" {
		host = DefaultAppDomain(app)
	}
	ingress := map[string]interface{}{
		"enabled":   true,
		"host":      host,
		"className": defaultIngressClassName,
	}
	if app.Configuration.TLS {
		issuer := app.Configuration.TLSIssuer
		if issuer == "" {
			issuer = defaultTLSIssuer
		}
		ingress["annotations"] = map[string]string{
			"cert-manager.io/cluster-issuer": issuer,
		}
		ingress["tls"] = []map[string]interface{}{
			{
				"hosts":      []string{host},
				"secretName": app.Name + "-tls",
			},
		}
	}
	appSchema["app"].(map[string]interface{})["ingress"] = ingress
	return appSchema
}

// appToCRSpec builds the KubeOperaApp CR's spec. registrySecretName is the
// name of a pre-created Secret (host-cluster, see ensureRegistrySecret) to
// wire in as an image pull secret -- empty means no private-registry
// credentials (the existing public-image path, unchanged). Callers must
// pass the SAME name consistently: CreateKubeOperaApp computes a fresh one
// when new credentials are given, UpdateKubeOperaApp must pass through
// whatever the CR already had (see its own comment) so an unrelated config
// edit doesn't silently wipe a previously-configured private image.
func appToCRSpec(app *models.App, cfg *config.Config, registrySecretName string) map[string]interface{} {
	var appSchema map[string]interface{}
	if app.EffectiveKind() == models.AppKindWeb {
		appSchema = webAppSchema(app)
	} else {
		appSchema = backgroundAppSchema(app)
	}

	// Sealed variables: the pod template carries their revision, so a
	// changed secret rolls the app even though the manifest's env entries
	// (secretKeyRef by name) stay the same.
	envRevision := models.EnvSecretRevision(app.Configuration.EnvVars)
	if envRevision != "" {
		podAnnotations, _ := appSchema["app"].(map[string]interface{})["podAnnotations"].(map[string]string)
		if podAnnotations == nil {
			podAnnotations = map[string]string{}
		}
		podAnnotations[envSecretRevisionAnnotation] = envRevision
		appSchema["app"].(map[string]interface{})["podAnnotations"] = podAnnotations
	}
	if registrySecretName != "" {
		// The generator already wires AppSpec.ImagePullSecrets into the
		// generated PodSpec (app-service/pkg/generator/generator.go) --
		// this only needs to reference the Secret by NAME. The Secret
		// itself is created directly in the tenant vCluster by
		// app-controller (never via this git-committed manifest), so no
		// credential material ever reaches git.
		appSchema["app"].(map[string]interface{})["imagePullSecrets"] = []string{registrySecretName}
	}

	spec := map[string]interface{}{
		"appID":        app.ID,
		"cloudSpaceID": app.CloudSpaceID,
		"schema":       appSchema,
		"git": map[string]interface{}{
			"url":             cfg.FluxGitURL,
			"branch":          cfg.FluxGitBranch,
			"secretRef":       cfg.FluxGitSecretRef,
			"secretNamespace": cfg.FluxGitSecretNamespace,
		},
		"flux": map[string]interface{}{
			"interval": cfg.FluxInterval,
			// Per-app, not the shared cfg default: each app already gets its
			// own namespace (app.Namespace == app name, set at creation in
			// app_handler.go) inside the tenant vCluster, and app-controller's
			// own EnsureKustomization falls back to app.Namespace the same
			// way when Spec.Flux.TargetNamespace is empty -- cfg.FluxTargetNamespace
			// only covers the case where app.Namespace itself is unset.
			"targetNamespace": firstNonEmpty(app.Namespace, cfg.FluxTargetNamespace),
			"prune":           true,
		},
	}
	if registrySecretName != "" {
		spec["registry"] = map[string]interface{}{
			"secretRef": registrySecretName,
		}
	}
	if envRevision != "" {
		// app-controller copies this host Secret (unsealed from the app's
		// SealedSecret) into the vCluster once it reaches this revision.
		spec["envSecret"] = map[string]interface{}{
			"secretRef": models.EnvSecretName(app.Name),
			"revision":  envRevision,
		}
	}
	if app.TenantCRName != "" {
		// Pins app-controller's own tenant resolution to this specific
		// Tenant CR instead of "whichever Ready vCluster for cloudSpaceID
		// comes back first" -- see KubeOperaAppSpec.TenantCRName.
		spec["tenantCRName"] = app.TenantCRName
	}
	return spec
}

// envVarsToSchema writes plain variables inline and sealed ones as a
// reference into the app's env Secret, so a sealed value never reaches the
// git-committed manifest.
func envVarsToSchema(appName string, envVars []models.EnvVar) []map[string]interface{} {
	if len(envVars) == 0 {
		return nil
	}
	result := make([]map[string]interface{}, 0, len(envVars))
	for _, e := range envVars {
		if e.Sealed != "" {
			result = append(result, map[string]interface{}{
				"name": e.Key,
				"valueFrom": map[string]interface{}{
					"secretKeyRef": map[string]interface{}{
						"name": models.EnvSecretName(appName),
						"key":  e.Key,
					},
				},
			})
			continue
		}
		result = append(result, map[string]interface{}{
			"name":  e.Key,
			"value": e.Value,
		})
	}
	return result
}
