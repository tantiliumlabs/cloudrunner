package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// Labels vcluster's syncer puts on the host copy of a pod: the namespace it
// lives in inside the vCluster. The app's own labels (app=<name>, set by
// the GitOps manifests) are copied over unchanged.
const (
	vclusterNamespaceLabel = "vcluster.loft.sh/namespace"
	appNameLabel           = "app"
	appNameLabelK8s        = "app.kubernetes.io/name"
	// Set on other synced objects, which don't always carry the label.
	vclusterObjectNamespaceAnnotation = "vcluster.loft.sh/object-namespace"
)

// HostPodLister implements ports.HostPodLister with the host clientset and
// the Tenant CRs.
type HostPodLister struct {
	clientset kubernetes.Interface
	tenants   tenantLookup
}

func NewHostPodLister(clientset kubernetes.Interface, tenants *CRClient) *HostPodLister {
	return &HostPodLister{clientset: clientset, tenants: tenants}
}

func (l *HostPodLister) VClusterNamespaces(ctx context.Context, cloudSpaceID string) ([]ports.VClusterNamespace, error) {
	ts, err := l.tenants.ListTenantsByCloudSpace(ctx, cloudSpaceID)
	if err != nil {
		return nil, err
	}
	var out []ports.VClusterNamespace
	for _, t := range ts {
		if t.Phase == "Ready" && t.Namespace != "" {
			out = append(out, ports.VClusterNamespace{CRName: t.CRName, HostNamespace: t.Namespace})
		}
	}
	return out, nil
}

func (l *HostPodLister) RunningPods(ctx context.Context, hostNamespace string) ([]ports.HostPod, error) {
	list, err := l.clientset.CoreV1().Pods(hostNamespace).List(ctx, metav1.ListOptions{FieldSelector: "status.phase=Running"})
	if err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", hostNamespace, err)
	}
	out := make([]ports.HostPod, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, hostPod(&list.Items[i]))
	}
	return out, nil
}

func hostPod(p *corev1.Pod) ports.HostPod {
	hp := ports.HostPod{Name: p.Name, VirtualNamespace: p.Labels[vclusterNamespaceLabel]}
	if hp.VirtualNamespace != "" {
		hp.AppName = p.Labels[appNameLabel]
		if hp.AppName == "" {
			hp.AppName = p.Labels[appNameLabelK8s]
		}
	}
	for _, c := range p.Spec.Containers {
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			hp.CPUCores += float64(q.MilliValue()) / 1000
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			hp.MemGB += float64(q.Value()) / (1024 * 1024 * 1024)
		}
	}
	return hp
}

// BoundVolumes lists the claims of apps in hostNamespace's vCluster. Ones with
// no virtual namespace are the vCluster's own storage, which belongs to no app.
func (l *HostPodLister) BoundVolumes(ctx context.Context, hostNamespace string) ([]ports.HostVolume, error) {
	list, err := l.clientset.CoreV1().PersistentVolumeClaims(hostNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list volume claims in %s: %w", hostNamespace, err)
	}
	var out []ports.HostVolume
	for i := range list.Items {
		if v, ok := hostVolume(&list.Items[i]); ok {
			out = append(out, v)
		}
	}
	return out, nil
}

func hostVolume(pvc *corev1.PersistentVolumeClaim) (ports.HostVolume, bool) {
	ns := pvc.Labels[vclusterNamespaceLabel]
	if ns == "" {
		ns = pvc.Annotations[vclusterObjectNamespaceAnnotation]
	}
	size, sized := pvc.Status.Capacity[corev1.ResourceStorage]
	if ns == "" || pvc.Status.Phase != corev1.ClaimBound || !sized {
		return ports.HostVolume{}, false
	}
	return ports.HostVolume{VirtualNamespace: ns, GB: float64(size.Value()) / (1024 * 1024 * 1024)}, true
}

// PodUsage reads metrics-server's current usage for the pods in hostNamespace.
func (l *HostPodLister) PodUsage(ctx context.Context, hostNamespace string) (map[string]ports.PodUsage, error) {
	raw, err := l.clientset.Discovery().RESTClient().Get().
		AbsPath("/apis/metrics.k8s.io/v1beta1/namespaces", hostNamespace, "pods").
		DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("pod metrics in %s: %w", hostNamespace, err)
	}
	return parsePodMetrics(raw)
}

type podMetricsList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Containers []struct {
			Usage map[string]string `json:"usage"`
		} `json:"containers"`
	} `json:"items"`
}

func parsePodMetrics(raw []byte) (map[string]ports.PodUsage, error) {
	var list podMetricsList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decode pod metrics: %w", err)
	}
	out := make(map[string]ports.PodUsage, len(list.Items))
	for _, item := range list.Items {
		var u ports.PodUsage
		for _, c := range item.Containers {
			if q, err := resource.ParseQuantity(c.Usage["cpu"]); err == nil {
				u.CPUCores += float64(q.MilliValue()) / 1000
			}
			if q, err := resource.ParseQuantity(c.Usage["memory"]); err == nil {
				u.MemGB += float64(q.Value()) / (1024 * 1024 * 1024)
			}
		}
		out[item.Metadata.Name] = u
	}
	return out, nil
}
