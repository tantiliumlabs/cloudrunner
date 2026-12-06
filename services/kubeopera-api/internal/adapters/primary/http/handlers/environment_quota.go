package handlers

import (
	"errors"
	"fmt"
	"math"
	"strconv"

	"k8s.io/apimachinery/pkg/api/resource"

	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
)

// VClusterSizing is what every new environment gets besides its app quota: the
// vCluster control plane, and the allowance for its own pods (Flux, KEDA, DNS)
// that counts against the quota alongside the apps.
type VClusterSizing struct {
	ControlPlane  kubernetesadapter.TenantQuota
	SystemReserve kubernetesadapter.TenantQuota
}

// DefaultVClusterSizing fits the dev cluster's nodes: about 0.75 cores and
// 680 MiB were measured for Flux, KEDA and DNS in a running environment.
var DefaultVClusterSizing = VClusterSizing{
	ControlPlane:  kubernetesadapter.TenantQuota{CPU: "1", Memory: "2Gi"},
	SystemReserve: kubernetesadapter.TenantQuota{CPU: "750m", Memory: "768Mi"},
}

// Smallest app quota allowed: below this even one small app can't start.
const (
	minAppCPUMilli = 100
	minAppMemBytes = 256 << 20
)

var errQuotaIncomplete = errors.New("app_cpu and app_memory must be set together")

// parseAppQuota validates an app quota and returns it in canonical form.
func parseAppQuota(cpu, memory string) (*kubernetesadapter.TenantQuota, error) {
	if cpu == "" || memory == "" {
		return nil, errQuotaIncomplete
	}
	c, err := resource.ParseQuantity(cpu)
	if err != nil {
		return nil, fmt.Errorf("invalid app_cpu %q", cpu)
	}
	m, err := resource.ParseQuantity(memory)
	if err != nil {
		return nil, fmt.Errorf("invalid app_memory %q", memory)
	}
	if c.MilliValue() < minAppCPUMilli {
		return nil, fmt.Errorf("app_cpu must be at least 100m")
	}
	if m.Value() < minAppMemBytes {
		return nil, fmt.Errorf("app_memory must be at least 256Mi")
	}
	return &kubernetesadapter.TenantQuota{CPU: c.String(), Memory: m.String()}, nil
}

// footprint is what an environment can take from its cloudspace.
type footprint struct {
	milliCPU int64
	memBytes int64
}

func (f *footprint) add(q *kubernetesadapter.TenantQuota) error {
	if q == nil {
		return nil
	}
	if q.CPU != "" {
		v, err := resource.ParseQuantity(q.CPU)
		if err != nil {
			return fmt.Errorf("invalid cpu %q", q.CPU)
		}
		f.milliCPU += v.MilliValue()
	}
	if q.Memory != "" {
		v, err := resource.ParseQuantity(q.Memory)
		if err != nil {
			return fmt.Errorf("invalid memory %q", q.Memory)
		}
		f.memBytes += v.Value()
	}
	return nil
}

// environmentFootprint is an environment's control plane, plus its apps' cap and
// system reserve when it has one. An environment without an app quota (made
// before quotas existed) counts its control plane only: its apps aren't capped,
// so there is nothing more to count.
func environmentFootprint(controlPlane, app, system *kubernetesadapter.TenantQuota) (footprint, error) {
	var f footprint
	if err := f.add(controlPlane); err != nil {
		return f, err
	}
	if app != nil {
		if err := f.add(app); err != nil {
			return f, err
		}
		if err := f.add(system); err != nil {
			return f, err
		}
	}
	return f, nil
}

// checkCloudSpaceCapacity checks that want fits in what the cloudspace's quota
// leaves after its other environments (all but exclude, the one being resized).
// A zero quota field means that dimension is unlimited.
func checkCloudSpaceCapacity(limit *cloudSpaceQuota, existing []kubernetesadapter.TenantSummary, exclude string, want footprint) error {
	if limit == nil || (limit.CPU <= 0 && limit.Memory <= 0) {
		return nil
	}
	var used footprint
	for _, e := range existing {
		if e.CRName == exclude {
			continue
		}
		f, err := environmentFootprint(e.ControlPlane, e.AppQuota, e.SystemReserve)
		if err != nil {
			// A CR we can't read shouldn't block everyone; it was validated
			// when written.
			continue
		}
		used.milliCPU += f.milliCPU
		used.memBytes += f.memBytes
	}
	if limit.CPU > 0 {
		capMilli := int64(limit.CPU) * 1000
		if used.milliCPU+want.milliCPU > capMilli {
			return fmt.Errorf("this environment needs %s of CPU, but only %s of this cloudspace's %s are left",
				formatCores(want.milliCPU), formatCores(max64(capMilli-used.milliCPU, 0)), formatCores(capMilli))
		}
	}
	if limit.Memory > 0 {
		capBytes := int64(limit.Memory) << 20
		if used.memBytes+want.memBytes > capBytes {
			return fmt.Errorf("this environment needs %s of memory, but only %s of this cloudspace's %s are left",
				formatGiB(want.memBytes), formatGiB(max64(capBytes-used.memBytes, 0)), formatGiB(capBytes))
		}
	}
	return nil
}

func formatCores(milli int64) string {
	if milli == 1000 {
		return "1 core"
	}
	return strconv.FormatFloat(float64(milli)/1000, 'f', -1, 64) + " cores"
}

func formatGiB(b int64) string {
	return strconv.FormatFloat(math.Round(float64(b)/(1<<30)*100)/100, 'f', -1, 64) + " GiB"
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
