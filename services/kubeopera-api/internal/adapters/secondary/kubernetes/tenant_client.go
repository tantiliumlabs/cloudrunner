package kubernetes

import (
	"context"
	"fmt"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// tenantCacheTTL bounds how long a resolved tenant vCluster clientset is
// reused before its kubeconfig Secret is re-read -- long enough to avoid a
// Secret Get on every Pods/Logs/Scale/Restart call, short enough that a
// re-provisioned vCluster (new kubeconfig) is picked up without a restart.
const tenantCacheTTL = 5 * time.Minute

type cachedTenantClientset struct {
	clientset *kubernetes.Clientset
	expiresAt time.Time
}

// errNoReadyTenant mirrors app-controller's own error for this same
// condition (internal/controller/tenant_resolver.go) -- there is no Ready
// vCluster for cloudSpaceID to operate against, and this resolver never
// auto-provisions one.
type errNoReadyTenant struct {
	cloudSpaceID string
}

func (e *errNoReadyTenant) Error() string {
	return fmt.Sprintf("no Ready vCluster found for cloudspace %s", e.cloudSpaceID)
}

// TenantClientResolver resolves a typed Kubernetes clientset scoped to a
// CloudSpace's Ready vCluster. Every per-app k8s operation (Pods/Events/
// Logs/Scale/Restart/live-status) needs this once apps actually live inside
// vClusters rather than the host cluster -- confirmed live end-to-end this
// session (Stage 0-2): a deployed app's Pods, Service, and Ingress all
// exist inside the tenant vCluster, not here.
//
// Mirrors app-controller's resolveTargetClient, but builds a
// *kubernetes.Clientset (matching KubernetesService's existing shape)
// instead of a controller-runtime client, and reuses kubeopera-api's own
// CRClient.ListTenantsByCloudSpace rather than a raw unstructured List.
type TenantClientResolver struct {
	crClient      *CRClient
	hostClientset *kubernetes.Clientset

	mu    sync.RWMutex
	cache map[string]cachedTenantClientset
}

func NewTenantClientResolver(crClient *CRClient, hostClientset *kubernetes.Clientset) *TenantClientResolver {
	return &TenantClientResolver{
		crClient:      crClient,
		hostClientset: hostClientset,
		cache:         make(map[string]cachedTenantClientset),
	}
}

// Resolve returns a clientset for cloudSpaceID's Ready vCluster, from cache
// when available and unexpired.
func (r *TenantClientResolver) Resolve(ctx context.Context, cloudSpaceID string) (*kubernetes.Clientset, error) {
	if cloudSpaceID == "" {
		return nil, fmt.Errorf("cloud space id is required")
	}

	if clientset, ok := r.fromCache(cloudSpaceID); ok {
		return clientset, nil
	}

	tenants, err := r.crClient.ListTenantsByCloudSpace(ctx, cloudSpaceID)
	if err != nil {
		return nil, fmt.Errorf("resolve tenant for cloudspace %s: %w", cloudSpaceID, err)
	}

	for _, t := range tenants {
		if t.Phase != "Ready" || t.KubeconfigSecret == "" {
			continue
		}

		clientset, err := r.buildClientset(ctx, t)
		if err != nil {
			return nil, err
		}
		r.storeCache(cloudSpaceID, clientset)
		return clientset, nil
	}

	return nil, &errNoReadyTenant{cloudSpaceID: cloudSpaceID}
}

// ResolveNamed returns a clientset for one specific Tenant CR (by its
// Kubernetes object name), for CloudSpaces that own more than one vCluster
// and need to disambiguate which one an operation targets. Empty
// tenantCRName delegates to Resolve, keeping today's "any Ready vCluster"
// behavior for apps/CRs created before this field existed.
func (r *TenantClientResolver) ResolveNamed(ctx context.Context, cloudSpaceID, tenantCRName string) (*kubernetes.Clientset, error) {
	if tenantCRName == "" {
		return r.Resolve(ctx, cloudSpaceID)
	}
	if cloudSpaceID == "" {
		return nil, fmt.Errorf("cloud space id is required")
	}

	cacheKey := cloudSpaceID + "/" + tenantCRName
	if clientset, ok := r.fromCache(cacheKey); ok {
		return clientset, nil
	}

	// GetTenant already verifies the CR's cloudspace-id label matches
	// cloudSpaceID, so a caller can't target another CloudSpace's vCluster
	// by guessing its Tenant CR name.
	t, err := r.crClient.GetTenant(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", tenantCRName, err)
	}
	if t.Phase != "Ready" || t.KubeconfigSecret == "" {
		return nil, &errNoReadyTenant{cloudSpaceID: cloudSpaceID}
	}

	clientset, err := r.buildClientset(ctx, *t)
	if err != nil {
		return nil, err
	}
	r.storeCache(cacheKey, clientset)
	return clientset, nil
}

func (r *TenantClientResolver) fromCache(key string) (*kubernetes.Clientset, bool) {
	r.mu.RLock()
	cached, ok := r.cache[key]
	r.mu.RUnlock()
	if ok && time.Now().Before(cached.expiresAt) {
		return cached.clientset, true
	}
	return nil, false
}

func (r *TenantClientResolver) storeCache(key string, clientset *kubernetes.Clientset) {
	r.mu.Lock()
	r.cache[key] = cachedTenantClientset{clientset: clientset, expiresAt: time.Now().Add(tenantCacheTTL)}
	r.mu.Unlock()
}

// buildClientset builds a typed clientset from one TenantSummary's exported
// kubeconfig Secret.
func (r *TenantClientResolver) buildClientset(ctx context.Context, t TenantSummary) (*kubernetes.Clientset, error) {
	secret, err := r.hostClientset.CoreV1().Secrets(r.crClient.cfg.TenantNamespace).Get(ctx, t.KubeconfigSecret, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get kubeconfig secret %s/%s: %w", r.crClient.cfg.TenantNamespace, t.KubeconfigSecret, err)
	}

	restCfg, err := clientcmd.RESTConfigFromKubeConfig(secret.Data["kubeconfig"])
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig from secret %s: %w", t.KubeconfigSecret, err)
	}

	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build clientset for tenant %s: %w", t.CRName, err)
	}
	return clientset, nil
}
