package karpenter

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func samplePool() *entity.NodePool {
	w := int32(10)
	mv := 3
	return &entity.NodePool{
		Name:         "general",
		Weight:       &w,
		Labels:       map[string]string{"team": "platform"},
		NodeClassRef: entity.NodeClassRef{Group: "karpenter.k8s.aws", Kind: "EC2NodeClass", Name: "default"},
		Requirements: []entity.NodeRequirement{
			{Key: "karpenter.sh/capacity-type", Operator: "In", Values: []string{"spot", "on-demand"}},
			{Key: "node.kubernetes.io/instance-type", Operator: "Exists", MinValues: &mv},
		},
		Taints:                 []entity.NodePoolTaint{{Key: "dedicated", Value: "gpu", Effect: "NoSchedule"}},
		ExpireAfter:            "720h",
		TerminationGracePeriod: "48h",
		Limits:                 map[string]string{"cpu": "1000", "memory": "1000Gi"},
		Disruption: entity.Disruption{
			ConsolidationPolicy: "WhenEmptyOrUnderutilized",
			ConsolidateAfter:    "1m",
			Budgets: []entity.Budget{
				{Nodes: "10%"},
				{Nodes: "0", Reasons: []string{"Drifted"}, Schedule: "0 9 * * mon-fri", Duration: "8h"},
			},
		},
	}
}

func TestNodePoolRoundTrip(t *testing.T) {
	in := samplePool()
	obj := nodePoolObject(in)

	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "spec", "expireAfter"); got != "720h" {
		t.Fatalf("expireAfter belongs in spec.template.spec (karpenter.sh/v1), got %q", got)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "disruption", "expireAfter"); found {
		t.Fatal("expireAfter must not be written under spec.disruption")
	}

	// The API server stores numbers as int64/float64 after a JSON round trip.
	out := toNodePool(jsonRoundTrip(t, obj))
	in.Ready, in.Conditions = false, []entity.Condition{}
	out.Conditions = []entity.Condition{}
	if !reflect.DeepEqual(*in, out) {
		t.Fatalf("round trip mismatch\n in: %+v\nout: %+v", *in, out)
	}
}

func TestValidateNodePool(t *testing.T) {
	if err := ValidateNodePool(samplePool()); err != nil {
		t.Fatalf("valid pool rejected: %v", err)
	}
	cases := map[string]func(p *entity.NodePool){
		"no name":          func(p *entity.NodePool) { p.Name = "" },
		"no node class":    func(p *entity.NodePool) { p.NodeClassRef = entity.NodeClassRef{} },
		"In without value": func(p *entity.NodePool) { p.Requirements[0].Values = nil },
		"bad operator":     func(p *entity.NodePool) { p.Requirements[0].Operator = "Equals" },
		"bad effect":       func(p *entity.NodePool) { p.Taints[0].Effect = "Never" },
		"bad policy":       func(p *entity.NodePool) { p.Disruption.ConsolidationPolicy = "Always" },
		"schedule only":    func(p *entity.NodePool) { p.Disruption.Budgets[1].Duration = "" },
		"budget no nodes":  func(p *entity.NodePool) { p.Disruption.Budgets[0].Nodes = "" },
	}
	for name, mutate := range cases {
		p := samplePool()
		mutate(p)
		if ValidateNodePool(p) == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}

func TestNodeClaimPhase(t *testing.T) {
	cases := []struct {
		conds []interface{}
		want  string
	}{
		{nil, "Launching"},
		{[]interface{}{cond("Launched", "True")}, "Registering"},
		{[]interface{}{cond("Launched", "True"), cond("Registered", "True")}, "Initializing"},
		{[]interface{}{cond("Ready", "True"), cond("Drifted", "True"), cond("Empty", "False")}, "Ready"},
	}
	for _, c := range cases {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"metadata": map[string]interface{}{"name": "nc", "labels": map[string]interface{}{"karpenter.sh/nodepool": "general"}},
			"status":   map[string]interface{}{"conditions": c.conds},
		}}
		got := toNodeClaim(obj)
		if got.Phase != c.want {
			t.Errorf("conditions %v: phase %q, want %q", c.conds, got.Phase, c.want)
		}
		if got.NodePool != "general" {
			t.Errorf("node pool label not read: %q", got.NodePool)
		}
	}
	ready := toNodeClaim(&unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "nc"},
		"status":   map[string]interface{}{"conditions": []interface{}{cond("Ready", "True"), cond("Drifted", "True")}},
	}})
	if !reflect.DeepEqual(ready.Disrupting, []string{"Drifted"}) {
		t.Errorf("disrupting = %v, want [Drifted]", ready.Disrupting)
	}
}

func TestDiscoveryAndList(t *testing.T) {
	c := fakeClient(t, true,
		pool("general"),
		claim("general-a", "general", true),
		claim("general-b", "general", false),
	)
	st := c.Status(context.Background(), false)
	if !st.Installed || st.Provider != "aws" || len(st.NodeClassKinds) != 1 || st.NodeClassKinds[0].Kind != "EC2NodeClass" {
		t.Fatalf("unexpected status: %+v", st)
	}
	pools, err := c.ListNodePools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 1 || pools[0].NodeCount != 2 || pools[0].ReadyNodes != 1 {
		t.Fatalf("unexpected pools: %+v", pools)
	}
}

func TestNotInstalled(t *testing.T) {
	c := fakeClient(t, false)
	if _, err := c.ListNodePools(context.Background()); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("want ErrNotInstalled, got %v", err)
	}
	if _, err := c.GetNodeClass(context.Background(), "EC2NodeClass", "default"); !errors.Is(err, ErrUnknownNodeClassKind) {
		t.Fatalf("want ErrUnknownNodeClassKind, got %v", err)
	}
}

func TestReplaceDeadNode(t *testing.T) {
	a := claim("spike-a", "spike", false)
	_ = unstructured.SetNestedField(a.Object, "node-a", "status", "nodeName")
	b := claim("spike-b", "spike", true)
	_ = unstructured.SetNestedField(b.Object, "node-b", "status", "nodeName")
	c := fakeClient(t, true, a, b)
	ctx := context.Background()

	var actions []string
	c.dyn.(*fakedynamic.FakeDynamicClient).PrependReactor("*", "nodeclaims", func(act clienttesting.Action) (bool, runtime.Object, error) {
		if named, ok := act.(interface{ GetName() string }); ok {
			actions = append(actions, act.GetVerb()+":"+named.GetName())
		}
		return false, nil, nil
	})
	name, err := c.ReplaceDeadNode(ctx, "node-a")
	if err != nil || name != "spike-a" {
		t.Fatalf("ReplaceDeadNode = %q, %v", name, err)
	}
	if !reflect.DeepEqual(actions, []string{"patch:spike-a", "delete:spike-a"}) {
		t.Errorf("actions = %v, want the drain deadline set before the delete", actions)
	}
	if _, err := c.dyn.Resource(nodeClaimGVR).Get(ctx, "spike-a", metav1.GetOptions{}); err == nil {
		t.Error("spike-a still exists")
	}
	if _, err := c.dyn.Resource(nodeClaimGVR).Get(ctx, "spike-b", metav1.GetOptions{}); err != nil {
		t.Errorf("spike-b was touched: %v", err)
	}
	if name, err := c.ReplaceDeadNode(ctx, "node-x"); err != nil || name != "" {
		t.Errorf("unowned node: %q, %v", name, err)
	}
}

// --- fakes ---

var ec2NodeClassGVR = schema.GroupVersionResource{Group: "karpenter.k8s.aws", Version: "v1", Resource: "ec2nodeclasses"}

func fakeClient(t *testing.T, installed bool, objs ...runtime.Object) *Client {
	t.Helper()
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	if installed {
		disc.Resources = []*metav1.APIResourceList{
			{GroupVersion: "karpenter.sh/v1", APIResources: []metav1.APIResource{
				{Name: "nodepools", Kind: "NodePool"}, {Name: "nodeclaims", Kind: "NodeClaim"},
			}},
			{GroupVersion: "karpenter.k8s.aws/v1", APIResources: []metav1.APIResource{
				{Name: "ec2nodeclasses", Kind: "EC2NodeClass"}, {Name: "ec2nodeclasses/status", Kind: "EC2NodeClass"},
			}},
		}
	}
	dyn := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		nodePoolGVR: "NodePoolList", nodeClaimGVR: "NodeClaimList", ec2NodeClassGVR: "EC2NodeClassList",
	}, objs...)
	return &Client{dyn: dyn, disc: disc}
}

func pool(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "karpenter.sh/v1", "kind": "NodePool",
		"metadata": map[string]interface{}{"name": name},
		"spec":     map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{}}},
	}}
}

func claim(name, pool string, ready bool) *unstructured.Unstructured {
	status := "False"
	if ready {
		status = "True"
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "karpenter.sh/v1", "kind": "NodeClaim",
		"metadata": map[string]interface{}{"name": name, "labels": map[string]interface{}{"karpenter.sh/nodepool": pool}},
		"status":   map[string]interface{}{"conditions": []interface{}{cond("Ready", status)}},
	}}
}

func cond(typ, status string) interface{} {
	return map[string]interface{}{"type": typ, "status": status}
}

func jsonRoundTrip(t *testing.T, obj *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	raw, err := obj.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	out := &unstructured.Unstructured{}
	if err := out.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	return out
}

// EKS Auto Mode is Karpenter run by AWS: its NodeClass lives in
// eks.amazonaws.com next to kinds that aren't NodeClasses.
func TestDiscoversEKSAutoMode(t *testing.T) {
	c := fakeClient(t, false)
	c.disc.(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "karpenter.sh/v1", APIResources: []metav1.APIResource{{Name: "nodepools", Kind: "NodePool"}}},
		{GroupVersion: "eks.amazonaws.com/v1", APIResources: []metav1.APIResource{
			{Name: "nodeclasses", Kind: "NodeClass"}, {Name: "ingressclassparams", Kind: "IngressClassParams"},
		}},
	}
	st := c.Status(context.Background(), true)
	if !st.Installed || st.Provider != "aws" || len(st.NodeClassKinds) != 1 || st.NodeClassKinds[0].Group != "eks.amazonaws.com" {
		t.Fatalf("status = %+v", st)
	}
}

func TestBootSeconds(t *testing.T) {
	obj := claim("a", "general", true)
	obj.SetCreationTimestamp(metav1.NewTime(mustTime(t, "2026-12-11T10:00:00Z")))
	conds := []interface{}{map[string]interface{}{"type": "Initialized", "status": "True", "lastTransitionTime": "2026-12-11T10:01:30Z"}}
	_ = unstructured.SetNestedSlice(obj.Object, conds, "status", "conditions")
	if got := toNodeClaim(obj).BootSeconds; got != 90 {
		t.Errorf("boot = %v, want 90", got)
	}
	if got := toNodeClaim(claim("b", "general", false)).BootSeconds; got != 0 {
		t.Errorf("a node still booting has no boot time, got %v", got)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
