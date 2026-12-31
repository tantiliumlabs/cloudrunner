package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestHoldANodeGroup(t *testing.T) {
	srv, kube := headroomServer(t)
	const path = "/api/v1/capacity/clusters/c1/holds/nodegroup/pool1"
	for _, c := range []struct {
		name, path, body string
		want             int
		has              string
	}{
		{"no autoscaler, nothing to hold", path, `{"minutes":120,"reason":"ramp"}`, 200, "not_needed"},
		{"no reason", path, `{"minutes":120}`, 400, "reason"},
		{"too long", path, `{"minutes":100000,"reason":"x"}`, 400, "minutes"},
		{"no karpenter", "/api/v1/capacity/clusters/c1/holds/karpenter/general", `{"minutes":5,"reason":"x"}`, 501, "Karpenter"},
		{"unowned nodes", "/api/v1/capacity/clusters/c1/holds/other/other", `{"minutes":5,"reason":"x"}`, 400, ""},
	} {
		if w := asPlimsoll(t, srv, http.MethodPut, c.path, c.body); w.Code != c.want || !strings.Contains(w.Body.String(), c.has) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
		}
	}

	// With a live cluster autoscaler the group's nodes are held.
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "cluster-autoscaler-status",
		Annotations: map[string]string{"cluster-autoscaler.kubernetes.io/last-updated": time.Now().UTC().Format("2006-01-02 15:04:05.999999999 -0700 MST")}}}
	if _, err := kube.CoreV1().ConfigMaps("kube-system").Create(t.Context(), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	held := func() bool {
		n, err := kube.CoreV1().Nodes().Get(t.Context(), "a1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return n.Annotations["cluster-autoscaler.kubernetes.io/scale-down-disabled"] == "true"
	}
	if w := asPlimsoll(t, srv, http.MethodPut, path, `{"minutes":120,"reason":"ramp"}`); w.Code != 200 || !held() {
		t.Errorf("hold: %d %s held %v", w.Code, w.Body.String(), held())
	}
	if w := asPlimsoll(t, srv, http.MethodDelete, path, ""); w.Code != 200 || held() || !strings.Contains(w.Body.String(), `"released":true`) {
		t.Errorf("release: %d %s held %v", w.Code, w.Body.String(), held())
	}
}
