package kubernetes

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
)

// Healer implements ports.Healer using the Kubernetes client-go library.
type Healer struct {
	client kubernetes.Interface
}

// NewHealer builds a Healer using in-cluster config, falling back to kubeconfig.
func NewHealer() (*Healer, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		// Fallback to kubeconfig for local dev.
		cfg, err = clientcmd.BuildConfigFromFlags("", clientcmd.RecommendedHomeFile)
		if err != nil {
			return nil, fmt.Errorf("k8s config: %w", err)
		}
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s client: %w", err)
	}
	return &Healer{client: client}, nil
}

// Execute dispatches the healing action to the Kubernetes API.
func (h *Healer) Execute(ctx context.Context, action ports.HealingAction) error {
	switch action.Type {
	case domain.ActionRestartPod:
		return h.restartPod(ctx, action.Namespace, action.TargetName)
	case domain.ActionCordonNode:
		return h.cordonNode(ctx, action.TargetName)
	case domain.ActionScaleDeployment:
		return h.scaleDeployment(ctx, action.Namespace, action.TargetName)
	default:
		return nil // notify-only, nothing to do
	}
}

// restartPod deletes the pod; the owning ReplicaSet/Deployment recreates it.
func (h *Healer) restartPod(ctx context.Context, namespace, name string) error {
	if namespace == "" {
		namespace = corev1.NamespaceDefault
	}
	return h.client.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{})
}

// cordonNode marks the node unschedulable to prevent new pods landing on it.
func (h *Healer) cordonNode(ctx context.Context, name string) error {
	patch := []byte(`{"spec":{"unschedulable":true}}`)
	_, err := h.client.CoreV1().Nodes().Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// scaleDeployment increments the deployment replica count by one (up to a safe cap of 20).
func (h *Healer) scaleDeployment(ctx context.Context, namespace, name string) error {
	if namespace == "" {
		namespace = corev1.NamespaceDefault
	}
	scale, err := h.client.AppsV1().Deployments(namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get scale: %w", err)
	}
	if scale.Spec.Replicas >= 20 {
		return nil // already at safe cap
	}
	scale.Spec.Replicas++
	_, err = h.client.AppsV1().Deployments(namespace).UpdateScale(ctx, name, scale, metav1.UpdateOptions{})
	return err
}
