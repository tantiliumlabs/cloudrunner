package service

import (
	"fmt"
	"sort"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// WorkloadClass classifies the scheduling priority and requirements of a pod
type WorkloadClass string

const (
	WorkloadClassLatencySensitive WorkloadClass = "latency_sensitive"
	WorkloadClassBatch            WorkloadClass = "batch"
	WorkloadClassGPU              WorkloadClass = "gpu"
	WorkloadClassStateful         WorkloadClass = "stateful"
	WorkloadClassStateless        WorkloadClass = "stateless"
)

// NodeScore holds the multi-dimensional score for placing a pod on a node
type NodeScore struct {
	NodeID          string
	ResourceFit     float64 // 0-1: how well resources match (0.35 weight)
	TopologySpread  float64 // 0-1: zone/host spread (0.25 weight)
	CostEfficiency  float64 // 0-1: cost vs capacity (0.20 weight)
	SpotRisk        float64 // 0-1: 1=on-demand safe, 0=high spot interruption (0.15 weight)
	DataLocality    float64 // 0-1: co-location with related pods (0.05 weight)
	Total           float64
	Rationale       string
}

// ClassifyWorkload determines the WorkloadClass of a pod based on its spec
func ClassifyWorkload(pod *entity.Pod) WorkloadClass {
	// GPU workload: any container requests nvidia.com/gpu
	req := pod.GetTotalRequestedResources()
	if req.GPUs > 0 {
		return WorkloadClassGPU
	}

	// Stateful: has a PVC annotation or label
	if _, ok := pod.Labels["statefulset.kubernetes.io/pod-name"]; ok {
		return WorkloadClassStateful
	}
	if _, ok := pod.Labels["app.kubernetes.io/component"]; ok {
		if strings.Contains(pod.Labels["app.kubernetes.io/component"], "database") ||
			strings.Contains(pod.Labels["app.kubernetes.io/component"], "storage") {
			return WorkloadClassStateful
		}
	}

	// Batch: owned by a Job or CronJob
	if _, ok := pod.Labels["job-name"]; ok {
		return WorkloadClassBatch
	}
	if _, ok := pod.Labels["batch.kubernetes.io/job-name"]; ok {
		return WorkloadClassBatch
	}

	// Latency-sensitive: Guaranteed QoS (requests == limits for all containers)
	if isGuaranteedQoS(pod) {
		return WorkloadClassLatencySensitive
	}

	return WorkloadClassStateless
}

// ScoreNode computes a multi-dimensional score for placing pod on node
func ScoreNode(pod *entity.Pod, node *entity.Node, allPods []*entity.Pod, spotPrices map[string]float64) NodeScore {
	score := NodeScore{NodeID: node.ID}

	// 1. ResourceFit (0.35): available resources after placing pod
	avail := node.TotalResources.Available(node.AllocatedResources)
	req := pod.GetTotalRequestedResources()
	if node.TotalResources.CPUMillis == 0 {
		score.ResourceFit = 0
	} else {
		cpuFit := 0.0
		if avail.CPUMillis >= req.CPUMillis && node.TotalResources.CPUMillis > 0 {
			cpuFit = 1.0 - float64(req.CPUMillis)/float64(node.TotalResources.CPUMillis)
		}
		memFit := 0.0
		if avail.MemoryBytes >= req.MemoryBytes && node.TotalResources.MemoryBytes > 0 {
			memFit = 1.0 - float64(req.MemoryBytes)/float64(node.TotalResources.MemoryBytes)
		}
		score.ResourceFit = (cpuFit + memFit) / 2
	}

	// 2. TopologySpread (0.25): prefer nodes in zones with fewer existing pods
	zoneCount := countPodsInZone(allPods, node.Zone)
	totalPods := len(allPods)
	if totalPods == 0 {
		score.TopologySpread = 1.0
	} else {
		score.TopologySpread = 1.0 - float64(zoneCount)/float64(totalPods)
	}

	// 3. CostEfficiency (0.20): spot instances preferred for batch; on-demand for latency
	wc := ClassifyWorkload(pod)
	if price, ok := spotPrices[node.InstanceType]; ok && price > 0 {
		// Spot node — great for batch, risky for latency-sensitive
		if wc == WorkloadClassBatch || wc == WorkloadClassStateless {
			score.CostEfficiency = 0.9
		} else {
			score.CostEfficiency = 0.3
		}
	} else {
		// On-demand
		if wc == WorkloadClassLatencySensitive || wc == WorkloadClassStateful {
			score.CostEfficiency = 0.8
		} else {
			score.CostEfficiency = 0.5
		}
	}

	// 4. SpotRisk (0.15): 1.0 = on-demand (safe), lower = spot interruption risk
	if node.Labels != nil {
		if node.Labels["karpenter.sh/capacity-type"] == "spot" {
			score.SpotRisk = 0.4
		} else {
			score.SpotRisk = 1.0
		}
	} else {
		score.SpotRisk = 1.0
	}
	// For latency-sensitive, penalise spot heavily
	if wc == WorkloadClassLatencySensitive && score.SpotRisk < 1.0 {
		score.SpotRisk = 0.1
	}

	// 5. DataLocality (0.05): prefer node already running pods from same namespace/app
	score.DataLocality = computeDataLocality(pod, node, allPods)

	// Weighted total
	score.Total = score.ResourceFit*0.35 +
		score.TopologySpread*0.25 +
		score.CostEfficiency*0.20 +
		score.SpotRisk*0.15 +
		score.DataLocality*0.05

	score.Rationale = fmt.Sprintf(
		"class=%s resourceFit=%.2f topologySpread=%.2f costEfficiency=%.2f spotRisk=%.2f dataLocality=%.2f total=%.2f",
		wc, score.ResourceFit, score.TopologySpread, score.CostEfficiency, score.SpotRisk, score.DataLocality, score.Total,
	)

	return score
}

// RecommendPlacement scores all candidate nodes and returns top-3 sorted by Total desc
func RecommendPlacement(pod *entity.Pod, candidates []*entity.Node, allPods []*entity.Pod) []NodeScore {
	scores := make([]NodeScore, 0, len(candidates))
	for _, n := range candidates {
		if n.State != entity.NodeStateReady {
			continue
		}
		avail := n.TotalResources.Available(n.AllocatedResources)
		if !avail.CanFit(pod.GetTotalRequestedResources()) {
			continue
		}
		scores = append(scores, ScoreNode(pod, n, allPods, nil))
	}

	sort.Slice(scores, func(i, j int) bool {
		return scores[i].Total > scores[j].Total
	})

	if len(scores) > 3 {
		return scores[:3]
	}
	return scores
}

// --- private helpers ---

func isGuaranteedQoS(pod *entity.Pod) bool {
	for _, c := range pod.Containers {
		if c.Resources.CPUMillis == 0 || c.Resources.MemoryBytes == 0 {
			return false
		}
	}
	// Simplified check: if requests are set for all containers consider it Guaranteed
	return len(pod.Containers) > 0
}

func countPodsInZone(pods []*entity.Pod, zone string) int {
	if zone == "" {
		return 0
	}
	count := 0
	for _, p := range pods {
		if p.Annotations != nil {
			if p.Annotations["topology.kubernetes.io/zone"] == zone {
				count++
			}
		}
	}
	return count
}

func computeDataLocality(pod *entity.Pod, node *entity.Node, allPods []*entity.Pod) float64 {
	appLabel, ok := pod.Labels["app"]
	if !ok || appLabel == "" {
		return 0.5
	}
	for _, p := range allPods {
		if p.NodeName == node.Name && p.Labels["app"] == appLabel && p.Namespace == pod.Namespace {
			return 1.0
		}
	}
	return 0.0
}
