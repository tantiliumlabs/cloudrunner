package kubernetes

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

const img = "ghcr.io/example/auth-service"
const dg = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

func dep(image string, gen, observed int64, replicas, updated, total, available int32, conds ...appsv1.DeploymentCondition) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "authapi", Namespace: "kubeopera-core", Generation: gen},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "sidecar", Image: "busybox"}, {Name: "authapi", Image: image}},
		}}},
		Status: appsv1.DeploymentStatus{ObservedGeneration: observed, Replicas: total, UpdatedReplicas: updated, AvailableReplicas: available, Conditions: conds},
	}
}

func TestDeploymentRollout_Phases(t *testing.T) {
	pin := domain.ImagePin{Tag: "abc1234", Digest: dg}
	cases := map[string]struct {
		d    *appsv1.Deployment
		want string
	}{
		"old image":     {dep(img+"@sha256:1111111111111111111111111111111111111111111111111111111111111111", 3, 3, 2, 2, 2, 2), "syncing"},
		"not observed":  {dep(img+"@"+dg, 4, 3, 2, 2, 2, 2), "progressing"},
		"half rolled":   {dep(img+"@"+dg, 4, 4, 2, 1, 3, 2), "progressing"},
		"old pods left": {dep(img+"@"+dg, 4, 4, 2, 2, 3, 2), "progressing"},
		"paused":        {dep(img+":old", 3, 3, 0, 0, 0, 0), "ready"},
		"ready":         {dep(img+"@"+dg, 4, 4, 2, 2, 2, 2), "ready"},
		"stalled": {dep(img+"@"+dg, 4, 4, 2, 1, 3, 2, appsv1.DeploymentCondition{
			Type: appsv1.DeploymentProgressing, Reason: "ProgressDeadlineExceeded", Message: "crashloop"}), "failed"},
	}
	for name, c := range cases {
		d := NewDeployments(fake.NewSimpleClientset(c.d))
		got, err := d.DeploymentRollout(context.Background(), "kubeopera-core", "authapi", img, pin)
		if err != nil || got.Phase != c.want {
			t.Errorf("%s: got %+v %v, want %s", name, got, err, c.want)
		}
	}
	d := NewDeployments(fake.NewSimpleClientset())
	if got, _ := d.DeploymentRollout(context.Background(), "kubeopera-core", "missing", img, pin); got.Phase != "absent" {
		t.Errorf("missing deployment: %+v", got)
	}
}

func TestImageMatches(t *testing.T) {
	if !ImageMatches(img+"@"+dg, img, domain.ImagePin{Tag: "x", Digest: dg}) {
		t.Error("digest form")
	}
	if !ImageMatches(img+":abc", img, domain.ImagePin{Tag: "abc"}) || ImageMatches(img+":abcd", img, domain.ImagePin{Tag: "abc"}) {
		t.Error("tag form")
	}
	if ImageMatches(img+"-v2@"+dg, img, domain.ImagePin{Digest: dg}) {
		t.Error("a longer image name must not match")
	}
	if !ImageMatches(img+":abc1234@"+dg, img, domain.ImagePin{Tag: "abc1234", Digest: dg}) {
		t.Error("tag+digest form")
	}
}
