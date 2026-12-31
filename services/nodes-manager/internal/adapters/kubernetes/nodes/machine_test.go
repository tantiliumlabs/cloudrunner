package nodes

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func TestMachineOf(t *testing.T) {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
			"topology.kubernetes.io/region":    "eu-north-1",
			"topology.kubernetes.io/zone":      "eu-north-1a",
			"node.kubernetes.io/instance-type": "m5.large",
			"karpenter.sh/capacity-type":       "spot",
		}},
		Status: corev1.NodeStatus{Capacity: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse("8Gi"),
		}},
	}
	want := entity.Machine{Region: "eu-north-1", Zone: "eu-north-1a", InstanceType: "m5.large", Spot: true, CPUMillis: 2000, MemoryBytes: 8 << 30}
	if got := machineOf(n); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	n.Labels = map[string]string{"beta.kubernetes.io/instance-type": "n2-standard-4", "failure-domain.beta.kubernetes.io/region": "europe-west1"}
	if got := machineOf(n); got.InstanceType != "n2-standard-4" || got.Region != "europe-west1" || got.Spot {
		t.Errorf("beta labels: %+v", got)
	}
}
