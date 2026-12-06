package kubernetes

import (
	"context"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// hostNamespaceTTL bounds how long a vCluster's host namespace is cached; it
// only changes if the vCluster is deleted and recreated.
const hostNamespaceTTL = 10 * time.Minute

// tenantLookup is the part of CRClient AppPodSource needs.
type tenantLookup interface {
	GetTenant(ctx context.Context, cloudSpaceID, name string) (*TenantSummary, error)
	ListTenantsByCloudSpace(ctx context.Context, cloudSpaceID string) ([]TenantSummary, error)
}

// AppPodSource implements ports.AppPodSource on top of the tenant-aware
// KubernetesService (which reads inside the app's vCluster) and the Tenant
// CRs (which say where that vCluster lives on the host).
type AppPodSource struct {
	k8s     ports.KubernetesService
	tenants tenantLookup

	mu    sync.Mutex
	cache map[string]cachedNamespace
}

type cachedNamespace struct {
	namespace string
	expiresAt time.Time
}

func NewAppPodSource(k8s ports.KubernetesService, tenants *CRClient) *AppPodSource {
	return &AppPodSource{k8s: k8s, tenants: tenants, cache: make(map[string]cachedNamespace)}
}

func (s *AppPodSource) AppPods(ctx context.Context, app *models.App) (*ports.AppPodSnapshot, error) {
	ns, err := s.hostNamespace(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return nil, err
	}
	deploy, err := s.k8s.GetDeployment(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	if err != nil {
		return nil, err
	}
	pods, err := s.k8s.GetPods(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	if err != nil {
		return nil, err
	}
	snap := &ports.AppPodSnapshot{HostNamespace: ns, Desired: deploy.Replicas.Desired}
	for _, p := range pods {
		snap.Pods = append(snap.Pods, podState(p))
	}
	return snap, nil
}

// HostNamespace is the app's vCluster namespace on the host cluster.
func (s *AppPodSource) HostNamespace(ctx context.Context, app *models.App) (string, error) {
	return s.hostNamespace(ctx, app.CloudSpaceID, app.TenantCRName)
}

// hostNamespace resolves the same vCluster resolveClientset does: the
// app's pinned Tenant CR, or else the cloudspace's first Ready one.
func (s *AppPodSource) hostNamespace(ctx context.Context, cloudSpaceID, tenantCRName string) (string, error) {
	key := cloudSpaceID + "/" + tenantCRName
	s.mu.Lock()
	c, ok := s.cache[key]
	s.mu.Unlock()
	if ok && time.Now().Before(c.expiresAt) {
		return c.namespace, nil
	}

	var ns string
	if tenantCRName != "" {
		t, err := s.tenants.GetTenant(ctx, cloudSpaceID, tenantCRName)
		if err != nil {
			return "", err
		}
		ns = t.Namespace
	} else {
		ts, err := s.tenants.ListTenantsByCloudSpace(ctx, cloudSpaceID)
		if err != nil {
			return "", err
		}
		for _, t := range ts {
			if t.Phase == "Ready" && t.KubeconfigSecret != "" {
				ns = t.Namespace
				break
			}
		}
	}
	if ns == "" {
		return "", fmt.Errorf("no ready vCluster namespace for cloudspace %s", cloudSpaceID)
	}
	s.mu.Lock()
	s.cache[key] = cachedNamespace{namespace: ns, expiresAt: time.Now().Add(hostNamespaceTTL)}
	s.mu.Unlock()
	return ns, nil
}

func podState(p *corev1.Pod) models.PodState {
	st := models.PodState{Namespace: p.Namespace, Name: p.Name}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			st.Ready = true
		}
	}
	limits := make(map[string]string)
	for _, c := range p.Spec.Containers {
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			limits[c.Name] = q.String()
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		c := models.ContainerState{
			Name: cs.Name, Image: cs.Image, RestartCount: int(cs.RestartCount),
			MemoryLimit: limits[cs.Name],
		}
		if w := cs.State.Waiting; w != nil {
			c.WaitingReason, c.WaitingMessage = w.Reason, w.Message
		}
		if t := cs.LastTerminationState.Terminated; t != nil {
			c.LastTerminationReason, c.LastExitCode, c.LastTerminatedAt = t.Reason, int(t.ExitCode), t.FinishedAt.Time
		}
		// A container killed for memory on its very first run has no
		// "last" state yet, only the current one.
		if t := cs.State.Terminated; t != nil && c.LastTerminationReason == "" {
			c.LastTerminationReason, c.LastExitCode, c.LastTerminatedAt = t.Reason, int(t.ExitCode), t.FinishedAt.Time
		}
		st.Containers = append(st.Containers, c)
	}
	return st
}
