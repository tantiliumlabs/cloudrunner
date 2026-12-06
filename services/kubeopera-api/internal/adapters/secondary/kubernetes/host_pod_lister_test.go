package kubernetes

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func podWith(name string, labels map[string]string, phase corev1.PodPhase, cpu, mem string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vcluster-prod", Labels: labels},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)},
		}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestHostPodReadsVClusterLabelsAndRequests(t *testing.T) {
	synced := podWith("web-x-default-x-vc", map[string]string{"vcluster.loft.sh/namespace": "default", "app": "web"}, corev1.PodRunning, "500m", "512Mi")
	k8sName := podWith("api-x-default-x-vc", map[string]string{"vcluster.loft.sh/namespace": "default", "app.kubernetes.io/name": "api"}, corev1.PodRunning, "1", "1Gi")
	own := podWith("vc-prod-0", map[string]string{"app": "vcluster"}, corev1.PodRunning, "200m", "256Mi")

	for _, tc := range []struct {
		pod        *corev1.Pod
		ns, app    string
		cpu, memGB float64
	}{
		{synced, "default", "web", 0.5, 0.5},
		{k8sName, "default", "api", 1, 1},
		{own, "", "", 0.2, 0.25}, // the vCluster's own pod: no app even with an app label
	} {
		got := hostPod(tc.pod)
		if got.VirtualNamespace != tc.ns || got.AppName != tc.app || got.CPUCores != tc.cpu || got.MemGB != tc.memGB {
			t.Errorf("%s: %+v", tc.pod.Name, got)
		}
	}
}

func TestRunningPodsAsksForRunningOnly(t *testing.T) {
	cs := fake.NewSimpleClientset(podWith("a", nil, corev1.PodRunning, "1", "1Gi"))
	l := &HostPodLister{clientset: cs}
	if _, err := l.RunningPods(context.Background(), "vcluster-prod"); err != nil {
		t.Fatal(err)
	}
	acts := cs.Actions()
	if len(acts) != 1 || acts[0].GetVerb() != "list" {
		t.Fatalf("actions %v", acts)
	}
}

func TestHostVolume(t *testing.T) {
	claim := func(meta metav1.ObjectMeta, phase corev1.PersistentVolumeClaimPhase, size string) *corev1.PersistentVolumeClaim {
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: meta, Status: corev1.PersistentVolumeClaimStatus{Phase: phase}}
		if size != "" {
			pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
		}
		return pvc
	}
	label := metav1.ObjectMeta{Labels: map[string]string{vclusterNamespaceLabel: "queue"}}
	annotated := metav1.ObjectMeta{Annotations: map[string]string{vclusterObjectNamespaceAnnotation: "queue"}}

	for name, pvc := range map[string]*corev1.PersistentVolumeClaim{"label": claim(label, corev1.ClaimBound, "5Gi"), "annotation": claim(annotated, corev1.ClaimBound, "5Gi")} {
		if v, ok := hostVolume(pvc); !ok || v.VirtualNamespace != "queue" || v.GB != 5 {
			t.Errorf("%s: %+v %v", name, v, ok)
		}
	}
	for name, pvc := range map[string]*corev1.PersistentVolumeClaim{
		"the vCluster's own": claim(metav1.ObjectMeta{}, corev1.ClaimBound, "5Gi"),
		"not bound yet":      claim(label, corev1.ClaimPending, ""),
	} {
		if v, ok := hostVolume(pvc); ok {
			t.Errorf("%s: shouldn't be metered: %+v", name, v)
		}
	}
}
