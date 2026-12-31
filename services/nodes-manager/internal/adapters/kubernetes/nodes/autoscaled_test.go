package nodes

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func aksNode(pool string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "aks-" + pool + "-1-vmss000000", Labels: map[string]string{
			"kubernetes.azure.com/agentpool": pool, "kubernetes.azure.com/cluster": "MC_shop"}},
		Spec:   corev1.NodeSpec{ProviderID: "azure:///subscriptions/s/resourceGroups/mc_shop/providers/Microsoft.Compute/virtualMachineScaleSets/aks-" + pool + "-1-vmss/virtualMachines/0"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
}

func caStatus(text string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "cluster-autoscaler-status",
		Annotations: map[string]string{"cluster-autoscaler.kubernetes.io/last-updated": time.Now().UTC().Format("2006-01-02 15:04:05.999999999 -0700 MST")}},
		Data: map[string]string{"status": text}}
}

func TestAutoscaledPoolByPool(t *testing.T) {
	yes, no := new(true), new(false)
	for name, c := range map[string]struct {
		in        CapacityInput
		status    string
		web, jobs *bool
		ca        bool
	}{
		"the cloud says":               {CapacityInput{GroupsSupported: true, Autoscaled: map[string]bool{"web": true, "jobs": false}}, "", yes, no, true},
		"the cloud wins over a status": {CapacityInput{GroupsSupported: true, Autoscaled: map[string]bool{"web": false, "jobs": false}}, "aks-web-1-vmss", no, no, true},
		"a tenant's, by status":        {CapacityInput{}, "nodeGroups:\n- name: aks-web-1-vmss\n  health: ok", yes, no, true},
		"a status naming no group":     {CapacityInput{}, "Cluster-wide: Health: Healthy", nil, nil, true},
		"nothing known":                {CapacityInput{}, "", nil, nil, false},
	} {
		kube := fake.NewClientset(aksNode("web"), aksNode("jobs"))
		if c.status != "" {
			kube = fake.NewClientset(aksNode("web"), aksNode("jobs"), caStatus(c.status))
		}
		s, err := NewInspector(kube, nil).Snapshot(t.Context(), c.in)
		if err != nil {
			t.Fatal(err)
		}
		if s.Capabilities.ClusterAutoscaler != c.ca || s.Capabilities.Distribution != entity.DistributionAKS {
			t.Errorf("%s: capabilities %+v", name, s.Capabilities)
		}
		same := func(a, b *bool) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
		for _, p := range s.Pools {
			if want := map[string]*bool{"web": c.web, "jobs": c.jobs}[p.Name]; !same(p.Autoscaled, want) {
				t.Errorf("%s: %s autoscaled wrong", name, p.Name)
			}
		}
	}
}

// On AWS being autoscaled is only a tag, so it isn't passed on.
func TestAutoscaledIsNotClaimedElsewhere(t *testing.T) {
	n := aksNode("web")
	n.Labels = map[string]string{"eks.amazonaws.com/nodegroup": "web"}
	s, err := NewInspector(fake.NewClientset(n), nil).Snapshot(t.Context(), CapacityInput{GroupsSupported: true, Autoscaled: map[string]bool{"web": true}})
	if err != nil || s.Pools[0].Autoscaled != nil || s.Capabilities.ClusterAutoscaler {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestCloudGroup(t *testing.T) {
	for id, want := range map[string]string{
		aksNode("web").Spec.ProviderID:                      "aks-web-1-vmss",
		"gce://p/europe-west1-b/gke-shop-web-1a2b3c4d-wxyz": "gke-shop-web-1a2b3c4d-grp",
		"aws:///eu-north-1a/i-0abc":                         "",
		"":                                                  "",
	} {
		if got := cloudGroup(&corev1.Node{Spec: corev1.NodeSpec{ProviderID: id}}); got != want {
			t.Errorf("cloudGroup(%q) = %q, want %q", id, got, want)
		}
	}
}
