package kubernetes

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodStateReadsWhatTheDiagnosisNeeds(t *testing.T) {
	killed := time.Date(2026, 11, 3, 9, 58, 0, 0, time.UTC)
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "api-1"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:      "api",
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}},
		}}},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "api", Image: "registry/api:v2", RestartCount: 0,
				// Killed on its first run: no LastTerminationState yet.
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(killed)}},
			}},
		},
	}
	st := podState(p)
	if st.Ready || st.Name != "api-1" || len(st.Containers) != 1 {
		t.Fatalf("unexpected pod state: %+v", st)
	}
	c := st.Containers[0]
	if c.LastTerminationReason != "OOMKilled" || c.LastExitCode != 137 || !c.LastTerminatedAt.Equal(killed) || c.MemoryLimit != "512Mi" {
		t.Fatalf("unexpected container state: %+v", c)
	}
}
