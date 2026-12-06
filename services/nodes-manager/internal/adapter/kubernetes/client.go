package kubernetes

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// Client represents a Kubernetes client wrapper
type Client struct {
	clientset kubernetes.Interface
	config    *rest.Config
	logger    logger.Logger
}

// NewClient creates a new Kubernetes client
func NewClient(kubeconfig string, logger logger.Logger) (*Client, error) {
	var config *rest.Config
	var err error

	if kubeconfig != "" {
		// Load from kubeconfig file
		config, err = loadConfig(kubeconfig)
	} else {
		// Load in-cluster config
		config, err = rest.InClusterConfig()
	}

	if err != nil {
		logger.Error("Failed to load Kubernetes config")
		return nil, err
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		logger.Error("Failed to create Kubernetes clientset")
		return nil, err
	}

	return &Client{
		clientset: clientset,
		config:    config,
		logger:    logger,
	}, nil
}

// RESTConfig is the config the client was built from.
func (c *Client) RESTConfig() *rest.Config { return c.config }

// GetNodes retrieves all nodes from the cluster
func (c *Client) GetNodes(ctx context.Context) (*corev1.NodeList, error) {
	return c.clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
}

// GetNode retrieves a specific node
func (c *Client) GetNode(ctx context.Context, name string) (*corev1.Node, error) {
	return c.clientset.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
}

// GetPods retrieves all pods from the cluster
func (c *Client) GetPods(ctx context.Context) (*corev1.PodList, error) {
	return c.clientset.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
}

// GetPodsInNamespace retrieves pods from a specific namespace
func (c *Client) GetPodsInNamespace(ctx context.Context, namespace string) (*corev1.PodList, error) {
	return c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
}

// GetPod retrieves a specific pod
func (c *Client) GetPod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return c.clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

// TaintNode adds a taint to a node
func (c *Client) TaintNode(ctx context.Context, nodeName string, taint *corev1.Taint) error {
	node, err := c.GetNode(ctx, nodeName)
	if err != nil {
		return err
	}

	node.Spec.Taints = append(node.Spec.Taints, *taint)
	_, err = c.clientset.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
	return err
}

// UntaintNode removes a taint from a node
func (c *Client) UntaintNode(ctx context.Context, nodeName string, key string) error {
	node, err := c.GetNode(ctx, nodeName)
	if err != nil {
		return err
	}

	var newTaints []corev1.Taint
	for _, taint := range node.Spec.Taints {
		if taint.Key != key {
			newTaints = append(newTaints, taint)
		}
	}
	node.Spec.Taints = newTaints

	_, err = c.clientset.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
	return err
}

// CordonNode cordons a node (prevents new pods from being scheduled)
func (c *Client) CordonNode(ctx context.Context, nodeName string) error {
	node, err := c.GetNode(ctx, nodeName)
	if err != nil {
		return err
	}

	node.Spec.Unschedulable = true
	_, err = c.clientset.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
	return err
}

// UncordonNode uncordons a node
func (c *Client) UncordonNode(ctx context.Context, nodeName string) error {
	node, err := c.GetNode(ctx, nodeName)
	if err != nil {
		return err
	}

	node.Spec.Unschedulable = false
	_, err = c.clientset.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
	return err
}

// loadConfig loads Kubernetes config from kubeconfig file
func loadConfig(kubeconfig string) (*rest.Config, error) {
	return nil, nil // Implementation depends on k8s client-go
}
