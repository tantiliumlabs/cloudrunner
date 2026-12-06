// Package live fetches real-time app telemetry using the vCluster's K8s API.
// It deliberately avoids calling external services (apm-gateway, log-gateway)
// that may not be reachable from inside the vCluster.
package live

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	metricsv1beta1 "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
)

// K8sFetcher retrieves live app data from the vCluster's K8s APIs.
type K8sFetcher struct {
	client        kubernetes.Interface
	metricsClient metricsv1beta1.Interface
}

func New(client kubernetes.Interface, metricsClient metricsv1beta1.Interface) *K8sFetcher {
	return &K8sFetcher{client: client, metricsClient: metricsClient}
}

// FetchAppLiveData gathers pod status, events, and optional metrics for an app.
func (f *K8sFetcher) FetchAppLiveData(ctx context.Context, appName, namespace string) (*domain.AppLiveData, error) {
	live := &domain.AppLiveData{
		AppID:     namespace + "/" + appName,
		Namespace: namespace,
		Metrics:   make(map[string]any),
		FetchedAt: time.Now().UTC(),
	}

	// List pods for this app using the app label selector.
	pods, err := f.client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("app=%s", appName),
	})
	if err != nil || len(pods.Items) == 0 {
		// Fall back to name prefix match.
		pods, err = f.client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return live, nil
		}
		// Filter by name prefix.
		var filtered corev1.PodList
		for _, p := range pods.Items {
			if len(p.Name) >= len(appName) && p.Name[:len(appName)] == appName {
				filtered.Items = append(filtered.Items, p)
			}
		}
		pods = &filtered
	}

	for _, pod := range pods.Items {
		ready := false
		for _, cond := range pod.Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				ready = true
				break
			}
		}
		restarts := int32(0)
		for _, cs := range pod.Status.ContainerStatuses {
			restarts += cs.RestartCount
		}
		live.PodStatus = append(live.PodStatus, domain.PodSummary{
			Name:         pod.Name,
			Phase:        string(pod.Status.Phase),
			Ready:        ready,
			RestartCount: restarts,
		})
	}

	// Recent warning events for pods in this namespace.
	events, err := f.client.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "type=Warning",
	})
	if err == nil {
		for _, e := range events.Items {
			if e.InvolvedObject.Name == appName ||
				(len(e.InvolvedObject.Name) > len(appName) && e.InvolvedObject.Name[:len(appName)] == appName) {
				live.Events = append(live.Events, fmt.Sprintf("[%s] %s: %s",
					e.Reason, e.InvolvedObject.Name, e.Message))
			}
		}
	}

	// Pod metrics (equivalent to kubectl top — optional, graceful degradation).
	if f.metricsClient != nil {
		podMetrics, err := f.metricsClient.MetricsV1beta1().PodMetricses(namespace).List(ctx, metav1.ListOptions{})
		if err == nil {
			var totalCPU, totalMem int64
			count := 0
			for _, pm := range podMetrics.Items {
				for _, c := range pm.Containers {
					cpu := c.Usage.Cpu().MilliValue()
					mem := c.Usage.Memory().Value() / (1024 * 1024) // MiB
					totalCPU += cpu
					totalMem += mem
					count++
				}
			}
			if count > 0 {
				live.Metrics["total_cpu_millis"] = totalCPU
				live.Metrics["total_memory_mib"] = totalMem
				live.Metrics["container_count"] = count
			}
		}
	}

	return live, nil
}
