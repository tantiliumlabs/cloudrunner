package kubernetes

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// PodAdapter adapts Kubernetes pods to domain entities
type PodAdapter struct {
	client *Client
	logger logger.Logger
}

// NewPodAdapter creates a new PodAdapter
func NewPodAdapter(client *Client, logger logger.Logger) *PodAdapter {
	return &PodAdapter{
		client: client,
		logger: logger,
	}
}

// GetAllPods retrieves all Kubernetes pods and converts them to domain entities
func (pa *PodAdapter) GetAllPods(ctx context.Context) ([]*entity.Pod, error) {
	kubePods, err := pa.client.GetPods(ctx)
	if err != nil {
		pa.logger.Error("Failed to get pods from Kubernetes")
		return nil, err
	}

	pods := make([]*entity.Pod, 0, len(kubePods.Items))
	for _, kubePod := range kubePods.Items {
		pod := pa.convertToEntity(&kubePod)
		pods = append(pods, pod)
	}

	return pods, nil
}

// GetPodsInNamespace retrieves Kubernetes pods from a namespace
func (pa *PodAdapter) GetPodsInNamespace(ctx context.Context, namespace string) ([]*entity.Pod, error) {
	kubePods, err := pa.client.GetPodsInNamespace(ctx, namespace)
	if err != nil {
		pa.logger.Error("Failed to get pods from Kubernetes")
		return nil, err
	}

	pods := make([]*entity.Pod, 0, len(kubePods.Items))
	for _, kubePod := range kubePods.Items {
		pod := pa.convertToEntity(&kubePod)
		pods = append(pods, pod)
	}

	return pods, nil
}

// GetPod retrieves a specific Kubernetes pod
func (pa *PodAdapter) GetPod(ctx context.Context, namespace, name string) (*entity.Pod, error) {
	kubePod, err := pa.client.GetPod(ctx, namespace, name)
	if err != nil {
		pa.logger.Error("Failed to get pod from Kubernetes")
		return nil, err
	}

	return pa.convertToEntity(kubePod), nil
}

// GetPendingPods returns only pending pods
func (pa *PodAdapter) GetPendingPods(ctx context.Context) ([]*entity.Pod, error) {
	kubePods, err := pa.client.GetPods(ctx)
	if err != nil {
		return nil, err
	}

	pods := make([]*entity.Pod, 0)
	for _, kubePod := range kubePods.Items {
		if kubePod.Status.Phase == corev1.PodPending {
			pods = append(pods, pa.convertToEntity(&kubePod))
		}
	}
	return pods, nil
}

func (pa *PodAdapter) convertToEntity(kubePod *corev1.Pod) *entity.Pod {
	pod := &entity.Pod{
		ID:          string(kubePod.UID),
		Name:        kubePod.Name,
		Namespace:   kubePod.Namespace,
		NodeName:    kubePod.Spec.NodeName,
		Labels:      kubePod.Labels,
		Annotations: kubePod.Annotations,
		CreatedAt:   kubePod.CreationTimestamp.Time,
		UpdatedAt:   time.Now(),
		Containers:  make([]entity.Container, 0, len(kubePod.Spec.Containers)),
		Tolerations: make([]entity.Toleration, 0),
	}

	if pod.Labels == nil {
		pod.Labels = make(map[string]string)
	}
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}

	// Map pod phase to status
	switch kubePod.Status.Phase {
	case corev1.PodPending:
		pod.Status = entity.PodStatusPending
	case corev1.PodRunning:
		pod.Status = entity.PodStatusRunning
	case corev1.PodSucceeded:
		pod.Status = entity.PodStatusSucceeded
	case corev1.PodFailed:
		pod.Status = entity.PodStatusFailed
	default:
		pod.Status = entity.PodStatusUnknown
	}

	// Map timestamps
	for _, cs := range kubePod.Status.ContainerStatuses {
		if cs.State.Running != nil && pod.StartedAt == nil {
			t := cs.State.Running.StartedAt.Time
			pod.StartedAt = &t
		}
		if cs.State.Terminated != nil && pod.TerminatedAt == nil {
			t := cs.State.Terminated.FinishedAt.Time
			pod.TerminatedAt = &t
		}
	}
	if kubePod.Status.StartTime != nil && pod.ScheduledAt == nil {
		t := kubePod.Status.StartTime.Time
		pod.ScheduledAt = &t
	}

	// Map priority
	if kubePod.Spec.Priority != nil {
		pod.Priority = *kubePod.Spec.Priority
	}

	// Map containers and aggregate resource requests
	totalReq := entity.ResourceAllocation{}
	for _, c := range kubePod.Spec.Containers {
		container := entity.Container{
			Name:  c.Name,
			Image: c.Image,
			Env:   make(map[string]string),
		}
		// Map env vars
		for _, e := range c.Env {
			if e.Value != "" {
				container.Env[e.Name] = e.Value
			}
		}
		// Map resource requests
		req := entity.ResourceAllocation{}
		if cpu, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			req.CPUMillis = cpu.MilliValue()
		}
		if mem, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			req.MemoryBytes = mem.Value()
		}
		if gpu, ok := c.Resources.Requests["nvidia.com/gpu"]; ok {
			req.GPUs = int32(gpu.Value())
		}
		container.Resources = req
		pod.Containers = append(pod.Containers, container)

		totalReq.CPUMillis += req.CPUMillis
		totalReq.MemoryBytes += req.MemoryBytes
		totalReq.GPUs += req.GPUs
	}
	pod.RequestedResource = totalReq

	// Map limits
	totalLimits := entity.ResourceAllocation{}
	for _, c := range kubePod.Spec.Containers {
		if cpu, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			totalLimits.CPUMillis += cpu.MilliValue()
		}
		if mem, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			totalLimits.MemoryBytes += mem.Value()
		}
	}
	pod.LimitedResource = totalLimits

	// Map tolerations
	for _, t := range kubePod.Spec.Tolerations {
		tol := entity.Toleration{
			Key:      t.Key,
			Operator: string(t.Operator),
			Value:    t.Value,
			Effect:   string(t.Effect),
		}
		if t.TolerationSeconds != nil {
			tol.Seconds = t.TolerationSeconds
		}
		pod.Tolerations = append(pod.Tolerations, tol)
	}

	// Map affinity
	if kubePod.Spec.Affinity != nil {
		pod.Affinity = mapAffinity(kubePod.Spec.Affinity)
	}

	return pod
}

func mapAffinity(a *corev1.Affinity) entity.PodAffinity {
	aff := entity.PodAffinity{}

	if a.NodeAffinity != nil {
		na := &entity.NodeAffinity{}
		if a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution != nil {
			for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
				nst := entity.NodeSelectorTerm{}
				for _, expr := range term.MatchExpressions {
					nst.MatchExpressions = append(nst.MatchExpressions, entity.NodeSelectorRequirement{
						Key:      expr.Key,
						Operator: string(expr.Operator),
						Values:   expr.Values,
					})
				}
				na.RequiredDuringScheduling = append(na.RequiredDuringScheduling, nst)
			}
		}
		aff.NodeAffinity = na
	}

	return aff
}
