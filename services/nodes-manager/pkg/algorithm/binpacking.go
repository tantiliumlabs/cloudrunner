package algorithm

import (
	"sort"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// FirstFitBinPacker implements the first-fit bin packing algorithm
type FirstFitBinPacker struct{}

// Pack packs items (pods) into bins (nodes) using first-fit strategy
func (ffbp *FirstFitBinPacker) Pack(pods []*entity.Pod, nodes []*entity.Node) map[string][]*entity.Pod {
	result := make(map[string][]*entity.Pod)

	for _, pod := range pods {
		placed := false
		for _, node := range nodes {
			// Check if pod can fit on node
			available := node.TotalResources.Available(node.AllocatedResources)
			if available.CanFit(pod.GetTotalRequestedResources()) {
				// Place pod on node
				result[node.ID] = append(result[node.ID], pod)
				// Update node's allocated resources
				req := pod.GetTotalRequestedResources()
				node.AllocatedResources.CPUMillis += req.CPUMillis
				node.AllocatedResources.MemoryBytes += req.MemoryBytes
				node.AllocatedResources.StorageBytes += req.StorageBytes
				node.AllocatedResources.GPUs += req.GPUs
				placed = true
				break
			}
		}

		if !placed {
			// Pod couldn't be placed, would need scale-up
			result["UNSCHEDULED"] = append(result["UNSCHEDULED"], pod)
		}
	}

	return result
}

// BestFitBinPacker implements the best-fit bin packing algorithm
type BestFitBinPacker struct{}

// Pack packs items (pods) into bins (nodes) using best-fit strategy
func (bfbp *BestFitBinPacker) Pack(pods []*entity.Pod, nodes []*entity.Node) map[string][]*entity.Pod {
	result := make(map[string][]*entity.Pod)

	for _, pod := range pods {
		var bestNode *entity.Node
		var bestScore int64 = -1

		for _, node := range nodes {
			available := node.TotalResources.Available(node.AllocatedResources)
			if available.CanFit(pod.GetTotalRequestedResources()) {
				// Calculate waste (smaller waste is better)
				req := pod.GetTotalRequestedResources()
				wastedCPU := available.CPUMillis - req.CPUMillis
				wastedMemory := available.MemoryBytes - req.MemoryBytes
				score := wastedCPU + wastedMemory

				// Choose node with least waste (best fit)
				if bestScore == -1 || score < bestScore {
					bestNode = node
					bestScore = score
				}
			}
		}

		if bestNode != nil {
			result[bestNode.ID] = append(result[bestNode.ID], pod)
			req := pod.GetTotalRequestedResources()
			bestNode.AllocatedResources.CPUMillis += req.CPUMillis
			bestNode.AllocatedResources.MemoryBytes += req.MemoryBytes
			bestNode.AllocatedResources.StorageBytes += req.StorageBytes
			bestNode.AllocatedResources.GPUs += req.GPUs
		} else {
			result["UNSCHEDULED"] = append(result["UNSCHEDULED"], pod)
		}
	}

	return result
}

// WorstFitBinPacker implements the worst-fit bin packing algorithm
type WorstFitBinPacker struct{}

// Pack packs items (pods) into bins (nodes) using worst-fit strategy
func (wfbp *WorstFitBinPacker) Pack(pods []*entity.Pod, nodes []*entity.Node) map[string][]*entity.Pod {
	result := make(map[string][]*entity.Pod)

	for _, pod := range pods {
		var bestNode *entity.Node
		var bestScore int64 = -1

		for _, node := range nodes {
			available := node.TotalResources.Available(node.AllocatedResources)
			if available.CanFit(pod.GetTotalRequestedResources()) {
				// Calculate available space (larger space is better)
				score := available.CPUMillis + available.MemoryBytes

				// Choose node with most available space (worst fit)
				if bestScore == -1 || score > bestScore {
					bestNode = node
					bestScore = score
				}
			}
		}

		if bestNode != nil {
			result[bestNode.ID] = append(result[bestNode.ID], pod)
			req := pod.GetTotalRequestedResources()
			bestNode.AllocatedResources.CPUMillis += req.CPUMillis
			bestNode.AllocatedResources.MemoryBytes += req.MemoryBytes
			bestNode.AllocatedResources.StorageBytes += req.StorageBytes
			bestNode.AllocatedResources.GPUs += req.GPUs
		} else {
			result["UNSCHEDULED"] = append(result["UNSCHEDULED"], pod)
		}
	}

	return result
}

// GetBinPacker returns a bin packer based on strategy
func GetBinPacker(strategy entity.BinPackingStrategy) BinPacker {
	switch strategy {
	case entity.BinPackingStrategyFirstFit:
		return &FirstFitBinPacker{}
	case entity.BinPackingStrategyBestFit:
		return &BestFitBinPacker{}
	case entity.BinPackingStrategyWorstFit:
		return &WorstFitBinPacker{}
	default:
		return &FirstFitBinPacker{}
	}
}

// BinPacker defines the interface for bin packing algorithms
type BinPacker interface {
	Pack(pods []*entity.Pod, nodes []*entity.Node) map[string][]*entity.Pod
}

// SortPodsByResourceRequest sorts pods by resource request in descending order
func SortPodsByResourceRequest(pods []*entity.Pod) {
	sort.Slice(pods, func(i, j int) bool {
		resourceI := pods[i].GetTotalRequestedResources()
		resourceJ := pods[j].GetTotalRequestedResources()
		return (resourceI.CPUMillis + resourceI.MemoryBytes) > (resourceJ.CPUMillis + resourceJ.MemoryBytes)
	})
}

// SortNodesByUtilization sorts nodes by utilization in ascending order
func SortNodesByUtilization(nodes []*entity.Node) {
	sort.Slice(nodes, func(i, j int) bool {
		utilI := calculateUtilization(nodes[i])
		utilJ := calculateUtilization(nodes[j])
		return utilI < utilJ
	})
}

// calculateUtilization calculates the utilization of a node
func calculateUtilization(node *entity.Node) float64 {
	if node.TotalResources.CPUMillis == 0 {
		return 0
	}
	cpuUtil := float64(node.AllocatedResources.CPUMillis) / float64(node.TotalResources.CPUMillis)
	memUtil := float64(node.AllocatedResources.MemoryBytes) / float64(node.TotalResources.MemoryBytes)
	return (cpuUtil + memUtil) / 2
}

// GetFragmentation returns a 0-1 score: higher means more wasted capacity across nodes
func GetFragmentation(nodes []*entity.Node) float64 {
	if len(nodes) == 0 {
		return 0
	}
	var waste float64
	var count int
	for _, n := range nodes {
		if n.TotalResources.CPUMillis == 0 {
			continue
		}
		util := float64(n.AllocatedResources.CPUMillis) / float64(n.TotalResources.CPUMillis)
		waste += 1 - util
		count++
	}
	if count == 0 {
		return 0
	}
	return waste / float64(count)
}
