package controller

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
	helmclient "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/helm"
)

// Control-plane size when Spec.Quota leaves it out (helm.DefaultValues' own).
const (
	defaultControlPlaneCPU    = "2"
	defaultControlPlaneMemory = "4Gi"
)

// namespaceQuota is the hard CPU and memory requests for the vCluster's host
// namespace: the control plane, the system reserve and the apps' quota. ok is
// false when the Tenant has no app quota.
func namespaceQuota(spec *v1alpha1.TenantSpec) (cpu, memory string, ok bool, err error) {
	if spec.AppQuota == nil || (spec.AppQuota.CPU == "" && spec.AppQuota.Memory == "") {
		return "", "", false, nil
	}
	cp := v1alpha1.ResourceQuota{CPU: orDefault(spec.Quota.CPU, defaultControlPlaneCPU), Memory: orDefault(spec.Quota.Memory, defaultControlPlaneMemory)}
	parts := []v1alpha1.ResourceQuota{cp, *spec.AppQuota}
	if spec.SystemReserve != nil {
		parts = append(parts, *spec.SystemReserve)
	}
	var totalCPU, totalMem resource.Quantity
	for _, p := range parts {
		if p.CPU != "" {
			q, err := resource.ParseQuantity(p.CPU)
			if err != nil {
				return "", "", false, fmt.Errorf("cpu %q: %w", p.CPU, err)
			}
			totalCPU.Add(q)
		}
		if p.Memory != "" {
			q, err := resource.ParseQuantity(p.Memory)
			if err != nil {
				return "", "", false, fmt.Errorf("memory %q: %w", p.Memory, err)
			}
			totalMem.Add(q)
		}
	}
	return totalCPU.String(), totalMem.String(), true, nil
}

// vclusterValues are the Helm values for a Tenant, with its quota when it has one.
func vclusterValues(spec *v1alpha1.TenantSpec) (map[string]interface{}, error) {
	values := helmclient.DefaultValues(spec.Quota.CPU, spec.Quota.Memory)
	cpu, memory, ok, err := namespaceQuota(spec)
	if err != nil {
		return nil, err
	}
	if ok {
		values = helmclient.WithQuota(values, cpu, memory)
	}
	return values, nil
}

// desiredValuesRevision changes with the quota, so a resize upgrades the
// release once. Tenants without an app quota keep the plain revision, so they
// aren't upgraded by this.
func desiredValuesRevision(spec *v1alpha1.TenantSpec) string {
	cpu, memory, ok, err := namespaceQuota(spec)
	if err != nil || !ok {
		return helmclient.ValuesRevision
	}
	return fmt.Sprintf("%s;quota=%s/%s", helmclient.ValuesRevision, cpu, memory)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
