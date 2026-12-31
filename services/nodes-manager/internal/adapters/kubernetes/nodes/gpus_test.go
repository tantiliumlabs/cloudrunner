package nodes

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func withGPUs(n int64) func(*corev1.Node) {
	return func(node *corev1.Node) {
		q := *resource.NewQuantity(n, resource.DecimalSI)
		if node.Status.Capacity == nil {
			node.Status.Capacity = corev1.ResourceList{}
		}
		node.Status.Capacity["nvidia.com/gpu"] = q
		node.Status.Allocatable["nvidia.com/gpu"] = q
	}
}

func askGPUs(limit string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(limit)}
	}
}

func TestSnapshotCountsGPUs(t *testing.T) {
	gpu := func(extra map[string]string) map[string]string {
		l := map[string]string{"karpenter.sh/nodepool": "gpu", "node.kubernetes.io/instance-type": "g4dn.xlarge"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	s := snapshot(t, "v1.31.0", "31", CapacityInput{Cloud: "aws", TKS: true, Karpenter: fakeKarpenter{pools: []entity.NodePool{{Name: "gpu"}, {Name: "general"}}}},
		// Ready: the device plugin offers its GPU, feature discovery named it.
		capNode("g1", gpu(map[string]string{gfdProduct: "Tesla-T4", gfdMemory: "15360", gfdCount: "1"}), withGPUs(1)),
		// Just joined: the driver is still going in, so only Karpenter's labels say.
		capNode("g2", gpu(map[string]string{awsGPUName: "t4", awsGPUMemory: "16384", awsGPUCount: "1"})),
		capNode("w1", map[string]string{"karpenter.sh/nodepool": "general"}),
		capPod("train", "g1", askGPUs("1")),
		capPod("web", "w1"),
		capPod("waiting", "", askGPUs("1")),
	)

	p := findPool(t, s, "gpu")
	if p.Allocatable.GPUs != 1 || p.Demand.GPUs != 1 {
		t.Errorf("allocatable %+v demand %+v", p.Allocatable, p.Demand)
	}
	want := []entity.PoolGPU{{Model: "T4", MemoryMiB: 16384, PerNode: 1, Nodes: 2, WaitingNodes: 1}}
	if len(p.GPUModels) != 1 || p.GPUModels[0] != want[0] {
		t.Errorf("models = %+v, want %+v", p.GPUModels, want)
	}
	if len(p.Machines) != 2 || p.Machines[0].GPUs != 1 || p.Machines[1].GPUs != 1 {
		t.Errorf("machines = %+v", p.Machines)
	}
	if g := findPool(t, s, "general"); len(g.GPUModels) != 0 || g.Allocatable.GPUs != 0 || g.Demand.GPUs != 0 {
		t.Errorf("a pool without GPUs says so: %+v", g)
	}
	if !p.GPUCapable || !s.Capabilities.GPUs {
		t.Errorf("gpu capable %v, cluster offers GPUs %v", p.GPUCapable, s.Capabilities.GPUs)
	}
	if len(s.Pending) != 1 || s.Pending[0].Request.GPUs != 1 {
		t.Errorf("pending = %+v", s.Pending)
	}
}

func TestGPUNames(t *testing.T) {
	for in, want := range map[string]string{
		"Tesla-T4": "T4", "t4": "T4", "nvidia-tesla-t4": "T4", "NVIDIA-L4": "L4", "a10g": "A10G",
		"NVIDIA-A100-SXM4-40GB": "A100-SXM4-40GB", "": "unknown",
	} {
		if got := shortGPUName(in); got != want {
			t.Errorf("shortGPUName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGKEGPUsCarryTheAcceleratorForPrices(t *testing.T) {
	n := capNode("gke-1", map[string]string{gkeAccelerator: "nvidia-l4", "node.kubernetes.io/instance-type": "g2-standard-4"}, withGPUs(1))
	if m := machineOf(n); m.GPUs != 1 || m.GPUModel != "nvidia-l4" {
		t.Errorf("machine = %+v", m)
	}
	if g := gpuOf(capNode("plain", nil)); g.count != 0 {
		t.Errorf("a node without GPUs has none: %+v", g)
	}
	// A request alone counts too, and a limit alone stands for the request.
	p := capPod("p", "n", func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests["amd.com/gpu"] = resource.MustParse("2")
	})
	if got := podGPUs(p); got != 2 {
		t.Errorf("podGPUs = %d", got)
	}
}

func TestWhichKarpenterPoolsMakeGPUNodes(t *testing.T) {
	in := func(key string, values ...string) entity.NodeRequirement {
		return entity.NodeRequirement{Key: key, Operator: "In", Values: values}
	}
	for name, c := range map[string]struct {
		pool entity.NodePool
		want bool
	}{
		"dev's gpu pool":    {entity.NodePool{Requirements: []entity.NodeRequirement{in("node.kubernetes.io/instance-type", "g4dn.xlarge", "g6.xlarge")}}, true},
		"GPU limit":         {entity.NodePool{Limits: map[string]string{"cpu": "4", "nvidia.com/gpu": "1"}}, true},
		"category p":        {entity.NodePool{Requirements: []entity.NodeRequirement{in("karpenter.k8s.aws/instance-category", "p")}}, true},
		"GPU count Gt 0":    {entity.NodePool{Requirements: []entity.NodeRequirement{{Key: "karpenter.k8s.aws/instance-gpu-count", Operator: "Gt", Values: []string{"0"}}}}, true},
		"Azure GPU SKU":     {entity.NodePool{Requirements: []entity.NodeRequirement{in("karpenter.azure.com/sku-gpu-name", "T4")}}, true},
		"general":           {entity.NodePool{Requirements: []entity.NodeRequirement{in("karpenter.k8s.aws/instance-category", "t", "m", "c")}}, false},
		"graviton t4g":      {entity.NodePool{Requirements: []entity.NodeRequirement{in("node.kubernetes.io/instance-type", "t4g.large")}}, false},
		"GPUs kept out":     {entity.NodePool{Requirements: []entity.NodeRequirement{{Key: "karpenter.k8s.aws/instance-gpu-count", Operator: "DoesNotExist"}}}, false},
		"no GPUs by count":  {entity.NodePool{Requirements: []entity.NodeRequirement{in("karpenter.k8s.aws/instance-gpu-count", "0")}}, false},
		"anything, no word": {entity.NodePool{}, false},
	} {
		if got := gpuCapable(c.pool); got != c.want {
			t.Errorf("%s: gpuCapable = %v, want %v", name, got, c.want)
		}
	}
}
