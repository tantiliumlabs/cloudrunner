package kubernetes

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// NodeAdapter adapts Kubernetes nodes to domain entities
type NodeAdapter struct {
	client *Client
	logger logger.Logger
}

// NewNodeAdapter creates a new NodeAdapter
func NewNodeAdapter(client *Client, logger logger.Logger) *NodeAdapter {
	return &NodeAdapter{
		client: client,
		logger: logger,
	}
}

// GetAllNodes retrieves all Kubernetes nodes and converts them to domain entities
func (na *NodeAdapter) GetAllNodes(ctx context.Context) ([]*entity.Node, error) {
	kubeNodes, err := na.client.GetNodes(ctx)
	if err != nil {
		na.logger.Error("Failed to get nodes from Kubernetes")
		return nil, err
	}

	nodes := make([]*entity.Node, 0, len(kubeNodes.Items))
	for _, kubeNode := range kubeNodes.Items {
		node := na.convertToEntity(&kubeNode)
		nodes = append(nodes, node)
	}

	return nodes, nil
}

// GetNode retrieves a specific Kubernetes node and converts it to a domain entity
func (na *NodeAdapter) GetNode(ctx context.Context, nodeName string) (*entity.Node, error) {
	kubeNode, err := na.client.GetNode(ctx, nodeName)
	if err != nil {
		na.logger.Error("Failed to get node from Kubernetes")
		return nil, err
	}

	return na.convertToEntity(kubeNode), nil
}

// CordonNode marks a node unschedulable. Passthrough to the underlying
// client -- see UncordonNode, its counterpart used by the auto-uncordon
// reconciler (internal/usecase/reconcile_cordon.go).
func (na *NodeAdapter) CordonNode(ctx context.Context, nodeName string) error {
	return na.client.CordonNode(ctx, nodeName)
}

// UncordonNode reverses a cordon. Passthrough to the underlying client's
// Client.CordonNode/UncordonNode, which were fully implemented but never
// called from anywhere in this codebase until the auto-uncordon
// reconciler (internal/usecase/reconcile_cordon.go) started using this.
func (na *NodeAdapter) UncordonNode(ctx context.Context, nodeName string) error {
	return na.client.UncordonNode(ctx, nodeName)
}

func (na *NodeAdapter) convertToEntity(kubeNode *corev1.Node) *entity.Node {
	node := &entity.Node{
		ID:          string(kubeNode.UID),
		Name:        kubeNode.Name,
		Labels:      kubeNode.Labels,
		Annotations: kubeNode.Annotations,
		Taints:      make([]entity.Taint, 0),
		Pods:        make([]string, 0),
		CreatedAt:   kubeNode.CreationTimestamp.Time,
		UpdatedAt:   time.Now(),
	}

	if node.Labels == nil {
		node.Labels = make(map[string]string)
	}

	// Determine cloud provider from labels
	if _, ok := kubeNode.Labels["eks.amazonaws.com/nodegroup"]; ok {
		node.CloudProvider = entity.CloudProviderAWS
	} else if _, ok := kubeNode.Labels["cloud.google.com/gke-nodepool"]; ok {
		node.CloudProvider = entity.CloudProviderGCP
	}

	// Extract instance ID and type from provider ID
	if kubeNode.Spec.ProviderID != "" {
		parts := strings.Split(kubeNode.Spec.ProviderID, "/")
		if len(parts) > 0 {
			node.InstanceID = parts[len(parts)-1]
		}
	}
	if it, ok := kubeNode.Labels["node.kubernetes.io/instance-type"]; ok {
		node.InstanceType = it
	} else if it, ok := kubeNode.Labels["beta.kubernetes.io/instance-type"]; ok {
		node.InstanceType = it
	}

	// Extract zone
	if zone, ok := kubeNode.Labels["topology.kubernetes.io/zone"]; ok {
		node.Zone = zone
	} else if zone, ok := kubeNode.Labels["failure-domain.beta.kubernetes.io/zone"]; ok {
		node.Zone = zone
	}

	// Map node state from conditions
	node.State = entity.NodeStateNotReady
	for _, cond := range kubeNode.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			if cond.Status == corev1.ConditionTrue {
				node.State = entity.NodeStateReady
			} else if cond.Reason == "KubeletNotReady" {
				node.State = entity.NodeStateUnreachable
			}
		}
	}
	if kubeNode.Spec.Unschedulable {
		node.State = entity.NodeStateDeprovisioning
	}

	// Map conditions
	node.Conditions = make([]entity.NodeCondition, 0, len(kubeNode.Status.Conditions))
	for _, c := range kubeNode.Status.Conditions {
		node.Conditions = append(node.Conditions, entity.NodeCondition{
			Type:               string(c.Type),
			Status:             string(c.Status),
			LastTransitionTime: c.LastTransitionTime.Time,
			Reason:             c.Reason,
			Message:            c.Message,
		})
	}

	// Map taints
	for _, t := range kubeNode.Spec.Taints {
		taint := entity.Taint{
			Key:    t.Key,
			Value:  t.Value,
			Effect: string(t.Effect),
		}
		if t.TimeAdded != nil {
			taint.TimeAdded = t.TimeAdded.Time
		}
		node.Taints = append(node.Taints, taint)
	}

	// Map total resources from capacity
	node.TotalResources = mapResources(kubeNode.Status.Capacity)

	// Map allocated resources from allocatable (what k8s makes available after OS overhead)
	node.AllocatedResources = entity.ResourceAllocation{}

	return node
}

func mapResources(rl corev1.ResourceList) entity.ResourceAllocation {
	alloc := entity.ResourceAllocation{}

	if cpu, ok := rl[corev1.ResourceCPU]; ok {
		alloc.CPUMillis = cpu.MilliValue()
	}
	if mem, ok := rl[corev1.ResourceMemory]; ok {
		alloc.MemoryBytes = mem.Value()
	}
	if storage, ok := rl[corev1.ResourceEphemeralStorage]; ok {
		alloc.StorageBytes = storage.Value()
	}
	if gpuQ, ok := rl["nvidia.com/gpu"]; ok {
		alloc.GPUs = int32(gpuQ.Value())
	}

	return alloc
}

// ensure resource package is used
var _ = resource.NewMilliQuantity
