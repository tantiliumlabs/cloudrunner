package ports

import "context"

// Scaler applies a scaling decision to the Kubernetes cluster.
type Scaler interface {
	// ScaleDeployment sets the deployment replica count.
	ScaleDeployment(ctx context.Context, namespace, name string, replicas int32) error
	// GetCurrentReplicas returns the current replica count for a deployment.
	GetCurrentReplicas(ctx context.Context, namespace, name string) (int32, error)
}
