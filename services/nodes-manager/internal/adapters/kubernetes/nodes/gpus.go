package nodes

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// GPU resources the device plugins expose: whole devices, never fractions.
var gpuResources = []corev1.ResourceName{"nvidia.com/gpu", "amd.com/gpu"}

func gpusIn(list corev1.ResourceList) int64 {
	var n int64
	for _, r := range gpuResources {
		n += qty(list, r, false)
	}
	return n
}

func podGPUs(p *corev1.Pod) int64 {
	var n int64
	for _, r := range gpuResources {
		req, lim := podResources(p, r)
		// Extended resources may be set as a limit only; the request is then
		// the limit.
		n += max(req, lim)
	}
	return n
}

// Labels that say which GPUs a node has. NVIDIA's GPU feature discovery
// (part of the GPU Operator) sets the nvidia.com ones once the driver is
// in. Karpenter on AWS sets its own when the node is created, so they are
// there before the driver; GKE names the accelerator, and its count comes
// from the device plugin.
const (
	gfdProduct     = "nvidia.com/gpu.product"
	gfdMemory      = "nvidia.com/gpu.memory" // MiB
	gfdCount       = "nvidia.com/gpu.count"
	awsGPUName     = "karpenter.k8s.aws/instance-gpu-name"
	awsGPUMemory   = "karpenter.k8s.aws/instance-gpu-memory" // MiB
	awsGPUCount    = "karpenter.k8s.aws/instance-gpu-count"
	gkeAccelerator = "cloud.google.com/gke-accelerator"
	unknownGPUKey  = "unknown"
)

type nodeGPU struct {
	model     string // short name: T4, L4, A10G
	cloudName string // the cloud's own name, for its price list
	memoryMiB int64
	count     int64 // devices the node has
	offered   int64 // devices it offers to pods now
}

// gpuOf reads a node's GPUs; count 0 when it has none.
func gpuOf(n *corev1.Node) nodeGPU {
	l := n.Labels
	g := nodeGPU{
		cloudName: l[gkeAccelerator],
		count:     gpusIn(n.Status.Capacity),
		offered:   gpusIn(n.Status.Allocatable),
	}
	if g.count == 0 {
		// The device plugin isn't running yet: the labels still say.
		g.count = firstNumber(l, gfdCount, awsGPUCount)
	}
	if g.count == 0 {
		return nodeGPU{}
	}
	g.model = shortGPUName(firstLabel(l, gfdProduct, awsGPUName, gkeAccelerator))
	g.memoryMiB = firstNumber(l, gfdMemory, awsGPUMemory)
	return g
}

func firstNumber(l map[string]string, keys ...string) int64 {
	for _, k := range keys {
		if n, err := strconv.ParseInt(l[k], 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// shortGPUName makes "Tesla-T4", "t4" and "nvidia-tesla-t4" all "T4", and
// "NVIDIA-A100-SXM4-40GB" "A100-SXM4-40GB".
func shortGPUName(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	for _, prefix := range []string{"NVIDIA-", "NVIDIA ", "TESLA-", "TESLA "} {
		s = strings.TrimPrefix(s, prefix)
	}
	if s == "" {
		return unknownGPUKey
	}
	return s
}

// addGPU counts one node's GPUs into its pool's models.
func addGPU(cp *entity.CapacityPool, g nodeGPU) {
	if g.count == 0 {
		return
	}
	for i := range cp.GPUModels {
		m := &cp.GPUModels[i]
		if m.Model == g.model && m.PerNode == g.count {
			m.Nodes++
			if g.offered < g.count {
				m.WaitingNodes++
			}
			m.MemoryMiB = max(m.MemoryMiB, g.memoryMiB)
			return
		}
	}
	m := entity.PoolGPU{Model: g.model, MemoryMiB: g.memoryMiB, PerNode: g.count, Nodes: 1}
	if g.offered < g.count {
		m.WaitingNodes = 1
	}
	cp.GPUModels = append(cp.GPUModels, m)
	sort.Slice(cp.GPUModels, func(a, b int) bool { return cp.GPUModels[a].Model < cp.GPUModels[b].Model })
}

// priceName is the name a price list knows the GPU by: the cloud's own
// where the node gives it, else the short name.
func (g nodeGPU) priceName() string {
	switch {
	case g.cloudName != "":
		return g.cloudName
	case g.model != unknownGPUKey:
		return g.model
	}
	return ""
}

// Karpenter requirement keys that, when a pool asks for them, mean it makes
// GPU nodes.
var gpuRequirementKeys = []string{
	"karpenter.k8s.aws/instance-gpu-count", "karpenter.k8s.aws/instance-gpu-name",
	"karpenter.k8s.aws/instance-gpu-manufacturer", "karpenter.k8s.aws/instance-gpu-memory",
	"karpenter.azure.com/sku-gpu-count", "karpenter.azure.com/sku-gpu-name", "karpenter.azure.com/sku-gpu-manufacturer",
}

// AWS GPU instance families: g4dn, g5, g6e, gr6, p4d, p5 and so on.
var awsGPUFamily = regexp.MustCompile(`^(g|gr|p)[0-9]`)

// gpuCapable says whether a Karpenter pool can make GPU nodes: it caps
// GPUs, or its requirements ask for GPU instances.
func gpuCapable(p entity.NodePool) bool {
	for _, r := range gpuResources {
		if _, ok := p.Limits[string(r)]; ok {
			return true
		}
	}
	for _, r := range p.Requirements {
		if r.Operator == "DoesNotExist" || r.Operator == "NotIn" {
			continue
		}
		if contains(gpuRequirementKeys, r.Key) {
			if r.Operator == "Lt" || (r.Operator == "In" && contains(r.Values, "0")) {
				continue
			}
			return true
		}
		if r.Operator != "In" {
			continue
		}
		for _, v := range r.Values {
			switch r.Key {
			case "karpenter.k8s.aws/instance-category":
				if v == "g" || v == "p" {
					return true
				}
			case "karpenter.k8s.aws/instance-family", "node.kubernetes.io/instance-type":
				if awsGPUFamily.MatchString(v) {
					return true
				}
			}
		}
	}
	return false
}
