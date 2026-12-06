package kubernetes

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const sha = "53ce196f17b5373dd86ba38e157474b93a57f8ae"

func TestParseClonedCommit(t *testing.T) {
	c := parseClonedCommit(sha + "\x1fAda Lovelace\x1fSundry changes: fix 'quotes'\n")
	if c == nil || c.SHA != sha || c.Author != "Ada Lovelace" || c.Message != "Sundry changes: fix 'quotes'" {
		t.Fatalf("got %+v", c)
	}
	for _, bad := range []string{"", "Error", "notasha\x1fa\x1fb", sha + "\x1fonly-author"} {
		if c := parseClonedCommit(bad); c != nil {
			t.Errorf("parseClonedCommit(%q) = %+v, want nil", bad, c)
		}
	}
}

func buildPod(clone corev1.ContainerState) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "build-b1-x", Namespace: buildNamespace, Labels: map[string]string{"job-name": "build-b1"}},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "clone", State: clone}},
		},
	}
}

func TestStageTimestampsReadsClonedCommit(t *testing.T) {
	ok := buildPod(corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
		ExitCode: 0, Message: sha + "\x1fAda\x1fFix it",
	}})
	k := &KanikoRunner{clientset: fake.NewSimpleClientset(ok)}
	clone, _, err := k.StageTimestamps(context.Background(), "build-b1")
	if err != nil {
		t.Fatal(err)
	}
	if clone.Status != "success" || clone.Commit == nil || clone.Commit.SHA != sha || clone.Commit.Message != "Fix it" {
		t.Fatalf("clone = %+v (commit %+v)", clone, clone.Commit)
	}

	failed := buildPod(corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
		ExitCode: 128, Message: sha + "\x1fAda\x1fFix it",
	}})
	k = &KanikoRunner{clientset: fake.NewSimpleClientset(failed)}
	clone, _, _ = k.StageTimestamps(context.Background(), "build-b1")
	if clone.Commit != nil {
		t.Errorf("a failed clone reported commit %+v", clone.Commit)
	}
}
