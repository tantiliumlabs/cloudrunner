package utils

import (
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// ResourceCalculator provides utility functions for resource calculations
type ResourceCalculator struct{}

// NewResourceCalculator creates a new ResourceCalculator
func NewResourceCalculator() *ResourceCalculator {
	return &ResourceCalculator{}
}

// CalculateTotalResources calculates total resources across multiple nodes
func (rc *ResourceCalculator) CalculateTotalResources(nodes []*entity.Node) entity.ResourceAllocation {
	total := entity.ResourceAllocation{}

	for _, node := range nodes {
		total.CPUMillis += node.TotalResources.CPUMillis
		total.MemoryBytes += node.TotalResources.MemoryBytes
		total.StorageBytes += node.TotalResources.StorageBytes
		total.GPUs += node.TotalResources.GPUs
	}

	return total
}

// CalculateAllocatedResources calculates allocated resources across multiple nodes
func (rc *ResourceCalculator) CalculateAllocatedResources(nodes []*entity.Node) entity.ResourceAllocation {
	total := entity.ResourceAllocation{}

	for _, node := range nodes {
		total.CPUMillis += node.AllocatedResources.CPUMillis
		total.MemoryBytes += node.AllocatedResources.MemoryBytes
		total.StorageBytes += node.AllocatedResources.StorageBytes
		total.GPUs += node.AllocatedResources.GPUs
	}

	return total
}

// CalculateAvailableResources calculates available resources across multiple nodes
func (rc *ResourceCalculator) CalculateAvailableResources(nodes []*entity.Node) entity.ResourceAllocation {
	total := entity.ResourceAllocation{}
	allocated := entity.ResourceAllocation{}

	for _, node := range nodes {
		total.CPUMillis += node.TotalResources.CPUMillis
		total.MemoryBytes += node.TotalResources.MemoryBytes
		total.StorageBytes += node.TotalResources.StorageBytes
		total.GPUs += node.TotalResources.GPUs

		allocated.CPUMillis += node.AllocatedResources.CPUMillis
		allocated.MemoryBytes += node.AllocatedResources.MemoryBytes
		allocated.StorageBytes += node.AllocatedResources.StorageBytes
		allocated.GPUs += node.AllocatedResources.GPUs
	}

	return total.Available(allocated)
}

// CalculateUtilizationPercentage calculates utilization percentage
func (rc *ResourceCalculator) CalculateUtilizationPercentage(allocated, total entity.ResourceAllocation) float64 {
	if total.CPUMillis == 0 && total.MemoryBytes == 0 {
		return 0
	}

	cpuUtil := float64(allocated.CPUMillis) / float64(total.CPUMillis)
	memUtil := float64(allocated.MemoryBytes) / float64(total.MemoryBytes)

	return (cpuUtil + memUtil) / 2 * 100
}

// CalculateFragmentation calculates the fragmentation percentage of nodes
func (rc *ResourceCalculator) CalculateFragmentation(nodes []*entity.Node) float64 {
	if len(nodes) == 0 {
		return 0
	}

	totalWaste := int64(0)
	totalAvailable := int64(0)

	for _, node := range nodes {
		available := node.TotalResources.Available(node.AllocatedResources)
		totalAvailable += available.CPUMillis + available.MemoryBytes

		// Fragmentation is a measure of how much space is wasted
		// due to inability to pack pods efficiently
		// Simplified: smallest unused gap on each node
		minGap := available.CPUMillis
		if available.MemoryBytes < minGap {
			minGap = available.MemoryBytes
		}

		totalWaste += minGap
	}

	if totalAvailable == 0 {
		return 0
	}

	return float64(totalWaste) / float64(totalAvailable)
}

// CanResourcesFit checks if resources can fit in available space
func (rc *ResourceCalculator) CanResourcesFit(required, available entity.ResourceAllocation) bool {
	return available.CanFit(required)
}

// ConvertCPUMillisToCore converts CPU in millicores to cores
func (rc *ResourceCalculator) ConvertCPUMillisToCore(millis int64) float64 {
	return float64(millis) / 1000.0
}

// ConvertMemoryBytesToGB converts memory in bytes to gigabytes
func (rc *ResourceCalculator) ConvertMemoryBytesToGB(bytes int64) float64 {
	return float64(bytes) / (1024 * 1024 * 1024)
}

// ConvertCPUCoreTomillis converts CPU cores to millicores
func (rc *ResourceCalculator) ConvertCPUCoreToMillis(cores float64) int64 {
	return int64(cores * 1000)
}

// ConvertMemoryGBToBytes converts memory in gigabytes to bytes
func (rc *ResourceCalculator) ConvertMemoryGBToBytes(gb float64) int64 {
	return int64(gb * 1024 * 1024 * 1024)
}
