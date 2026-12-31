package kubernetes

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// Deployments reads platform Deployments (read-only) to verify a gitops
// deploy: Flux applied the pin and the rollout finished.
type Deployments struct {
	clientset kubernetes.Interface
}

var _ ports.DeploymentReader = (*Deployments)(nil)

func NewDeployments(clientset kubernetes.Interface) *Deployments {
	return &Deployments{clientset: clientset}
}

// ImageMatches reports whether a container image is imageName at pin.
// kustomize renders a pin with a digest as name@digest (the tag dropped),
// and one without as name:tag.
func ImageMatches(image, imageName string, pin domain.ImagePin) bool {
	if pin.Digest != "" {
		base, digest, ok := strings.Cut(image, "@")
		return ok && digest == pin.Digest && (base == imageName || strings.HasPrefix(base, imageName+":"))
	}
	return image == imageName+":"+pin.Tag
}

// DeploymentRollout implements ports.DeploymentReader. Phases follow
// AppRollout: syncing (Flux hasn't applied the pin yet), progressing,
// ready, failed (the rollout's progress deadline passed). absent means there
// is no such Deployment; whether that's a failure is the caller's call.
func (d *Deployments) DeploymentRollout(ctx context.Context, namespace, name, imageName string, pin domain.ImagePin) (*ports.AppRollout, error) {
	dep, err := d.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &ports.AppRollout{Phase: "absent", Message: fmt.Sprintf("deployment %s/%s not found", namespace, name)}, nil
	}
	if err != nil {
		return nil, err
	}
	return rolloutOf(dep, imageName, pin), nil
}

func rolloutOf(dep *appsv1.Deployment, imageName string, pin domain.ImagePin) *ports.AppRollout {
	applied := false
	for _, c := range dep.Spec.Template.Spec.Containers {
		if ImageMatches(c.Image, imageName, pin) {
			applied = true
		}
	}
	if !applied && dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0 {
		// Paused (dev's night mode also suspends Flux): nothing runs, so
		// there is no rollout to wait for. Flux applies the pin on resume.
		return &ports.AppRollout{Phase: "ready", Message: "scaled to zero: the new image is pinned and starts when the app is resumed"}
	}
	if !applied {
		return &ports.AppRollout{Phase: "syncing", Message: "waiting for Flux to apply the new image"}
	}
	st := dep.Status
	if dep.Generation > st.ObservedGeneration {
		return &ports.AppRollout{Phase: "progressing", Message: "rollout not started yet"}
	}
	for _, c := range st.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason == "ProgressDeadlineExceeded" {
			return &ports.AppRollout{Phase: "failed", Message: "rollout stalled: " + c.Message}
		}
	}
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	if st.UpdatedReplicas >= want && st.Replicas == st.UpdatedReplicas && st.AvailableReplicas >= want {
		return &ports.AppRollout{Phase: "ready", Message: fmt.Sprintf("%d/%d replicas ready", st.AvailableReplicas, want)}
	}
	return &ports.AppRollout{Phase: "progressing", Message: fmt.Sprintf("%d/%d updated, %d available", st.UpdatedReplicas, want, st.AvailableReplicas)}
}
