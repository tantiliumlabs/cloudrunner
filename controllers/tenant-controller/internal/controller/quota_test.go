package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
	helmclient "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/helm"
)

func TestNamespaceQuotaAddsControlPlaneSystemAndApps(t *testing.T) {
	spec := &v1alpha1.TenantSpec{
		Quota:         v1alpha1.TenantQuota{CPU: "1", Memory: "2Gi"},
		SystemReserve: &v1alpha1.ResourceQuota{CPU: "750m", Memory: "768Mi"},
		AppQuota:      &v1alpha1.ResourceQuota{CPU: "2", Memory: "4Gi"},
	}
	cpu, mem, ok, err := namespaceQuota(spec)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if cpu != "3750m" || mem != "6912Mi" {
		t.Fatalf("got %s / %s", cpu, mem)
	}
}

func TestNamespaceQuotaDefaultsAndAbsence(t *testing.T) {
	if _, _, ok, _ := namespaceQuota(&v1alpha1.TenantSpec{}); ok {
		t.Fatal("no app quota means no namespace quota")
	}
	// An unsized control plane counts at the chart default (2 cores, 4Gi).
	cpu, mem, ok, err := namespaceQuota(&v1alpha1.TenantSpec{AppQuota: &v1alpha1.ResourceQuota{CPU: "500m", Memory: "1Gi"}})
	if err != nil || !ok || cpu != "2500m" || mem != "5Gi" {
		t.Fatalf("got %s / %s ok=%v err=%v", cpu, mem, ok, err)
	}
	if _, _, _, err := namespaceQuota(&v1alpha1.TenantSpec{AppQuota: &v1alpha1.ResourceQuota{CPU: "lots"}}); err == nil {
		t.Fatal("an invalid quantity must be an error")
	}
}

func TestQuotaValuesAndRevision(t *testing.T) {
	plain := &v1alpha1.TenantSpec{Quota: v1alpha1.TenantQuota{CPU: "1", Memory: "2Gi"}}
	values, err := vclusterValues(plain)
	if err != nil {
		t.Fatal(err)
	}
	policies, _ := values["policies"].(map[string]interface{})
	if _, has := policies["resourceQuota"]; has {
		t.Fatal("an environment without an app quota must not get a resource quota")
	}
	if np, _ := policies["networkPolicy"].(map[string]interface{}); np["enabled"] != true {
		t.Fatal("every environment gets network isolation, quota or not")
	}
	if desiredValuesRevision(plain) != helmclient.ValuesRevision {
		t.Fatal("existing environments must keep the plain revision, so they aren't upgraded")
	}

	sized := *plain
	sized.AppQuota = &v1alpha1.ResourceQuota{CPU: "1", Memory: "1Gi"}
	values, err = vclusterValues(&sized)
	if err != nil {
		t.Fatal(err)
	}
	quota := values["policies"].(map[string]interface{})["resourceQuota"].(map[string]interface{})["quota"].(map[string]interface{})
	if quota["requests.cpu"] != "2" || quota["requests.memory"] != "3Gi" {
		t.Fatalf("quota %v", quota)
	}
	if v, present := quota["count/pods"]; !present || v != nil {
		t.Fatal("the chart's default pod cap must be removed with a nil")
	}

	tenant := &v1alpha1.Tenant{Spec: sized, ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{valuesRevisionAnnotation: helmclient.ValuesRevision}}}
	if !valuesOutOfDate(tenant) {
		t.Fatal("adding a quota must upgrade the release")
	}
	tenant.Annotations[valuesRevisionAnnotation] = desiredValuesRevision(&sized)
	if valuesOutOfDate(tenant) {
		t.Fatal("an applied quota must not upgrade again")
	}
	tenant.Spec.AppQuota = &v1alpha1.ResourceQuota{CPU: "2", Memory: "1Gi"}
	if !valuesOutOfDate(tenant) {
		t.Fatal("a resize must upgrade the release")
	}
}
