package kubernetes

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Scaler implements ports.Scaler using client-go.
type Scaler struct {
	client kubernetes.Interface
}

// NewScaler builds a Scaler using in-cluster config, falling back to kubeconfig.
func NewScaler() (*Scaler, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.BuildConfigFromFlags("", clientcmd.RecommendedHomeFile)
		if err != nil {
			return nil, fmt.Errorf("k8s config: %w", err)
		}
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s client: %w", err)
	}
	return &Scaler{client: client}, nil
}

// ScaleDeployment sets the number of replicas for a deployment.
func (s *Scaler) ScaleDeployment(ctx context.Context, namespace, name string, replicas int32) error {
	if namespace == "" {
		namespace = corev1.NamespaceDefault
	}
	scale, err := s.client.AppsV1().Deployments(namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get scale: %w", err)
	}
	scale.Spec.Replicas = replicas
	_, err = s.client.AppsV1().Deployments(namespace).UpdateScale(ctx, name, scale, metav1.UpdateOptions{})
	return err
}

// GetCurrentReplicas returns the current replica count for a deployment.
func (s *Scaler) GetCurrentReplicas(ctx context.Context, namespace, name string) (int32, error) {
	if namespace == "" {
		namespace = corev1.NamespaceDefault
	}
	scale, err := s.client.AppsV1().Deployments(namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0, err
	}
	return scale.Spec.Replicas, nil
}
