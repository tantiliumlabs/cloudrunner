package headroom

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

var target = Target{Kind: entity.PoolKarpenter, Pool: "general",
	NodeSelector: map[string]string{"karpenter.sh/nodepool": "general"},
	Tolerations:  []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "web", Effect: corev1.TaintEffectNoSchedule}}}

func change(replicas int32, cpu int64, mem int64) Change {
	return Change{Replicas: replicas, PodCPUMillis: cpu, PodMemoryBytes: mem, Actor: "plimsoll", Reason: "test"}
}

func writes(kube *fake.Clientset) []string {
	var out []string
	for _, a := range kube.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "update" {
			out = append(out, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	return out
}

func TestSetCreatesPlaceholdersBelowEveryRealPod(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset()
	m := New(kube)
	got, err := m.Set(ctx, target, change(3, 500, 1<<30))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replicas != 3 || got.PodCPUMillis != 500 || got.PodMemoryBytes != 1<<30 || got.Pool != "general" || got.Kind != entity.PoolKarpenter {
		t.Fatalf("set = %+v", got)
	}
	pc, err := kube.SchedulingV1().PriorityClasses().Get(ctx, PriorityClass, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pc.Value != -10 || *pc.PreemptionPolicy != corev1.PreemptNever || pc.GlobalDefault {
		t.Errorf("priority class = %+v", pc)
	}
	d, err := kube.AppsV1().Deployments(Namespace).Get(ctx, Name(target.Kind, target.Pool), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec := d.Spec.Template.Spec
	if spec.PriorityClassName != PriorityClass || spec.NodeSelector["karpenter.sh/nodepool"] != "general" ||
		len(spec.Tolerations) != 1 || *spec.TerminationGracePeriodSeconds != 0 || *spec.AutomountServiceAccountToken {
		t.Errorf("pod spec = %+v", spec)
	}
	if d.Spec.Template.Labels[entity.HeadroomLabel] != "true" || d.Spec.Template.Labels[entity.HeadroomPoolLabel] != "general" {
		t.Errorf("pod labels = %v: the snapshot counts placeholders by them", d.Spec.Template.Labels)
	}
	if d.Spec.Template.Annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] != "true" {
		t.Error("placeholders must never block a node's removal")
	}
	lim := spec.Containers[0].Resources.Limits
	if lim.Cpu().MilliValue() != 500 || lim.Memory().Value() != 1<<30 {
		t.Errorf("limits = %v", lim)
	}
	list, err := m.List(ctx)
	if err != nil || len(list) != 1 || list[0].Replicas != 3 || list[0].UpdatedBy != "plimsoll" {
		t.Errorf("list = %+v, %v", list, err)
	}
}

func TestSetTwiceWritesOnce(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset()
	m := New(kube)
	for range 3 {
		if _, err := m.Set(ctx, target, change(2, 250, 256<<20)); err != nil {
			t.Fatal(err)
		}
	}
	var deploymentWrites int
	for _, w := range writes(kube) {
		if w == "create deployments" || w == "update deployments" {
			deploymentWrites++
		}
	}
	if deploymentWrites != 1 {
		t.Errorf("deployment writes = %d (%v), want 1: a repeated call must change nothing", deploymentWrites, writes(kube))
	}
	if _, err := m.Set(ctx, target, change(4, 250, 256<<20)); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(ctx, target.Kind, target.Pool); got == nil || got.Replicas != 4 {
		t.Errorf("after resize: %+v", got)
	}
}

func TestOnlyRaiseRefusesToLower(t *testing.T) {
	ctx := context.Background()
	m := New(fake.NewClientset())
	if _, err := m.Set(ctx, target, change(4, 500, 1<<30)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]Change{
		"fewer":            change(3, 500, 1<<30),
		"less memory each": change(8, 500, 256<<20), // more CPU, less memory
		"to zero":          change(0, 0, 0),
	} {
		c.OnlyRaise = true
		if _, err := m.Set(ctx, target, c); !errors.Is(err, ErrWouldLower) {
			t.Errorf("%s: err = %v, want ErrWouldLower", name, err)
		}
	}
	up := change(5, 500, 1<<30)
	up.OnlyRaise = true
	if got, err := m.Set(ctx, target, up); err != nil || got.Replicas != 5 {
		t.Errorf("raise: %+v %v", got, err)
	}
	if got, err := m.Set(ctx, target, change(1, 500, 1<<30)); err != nil || got.Replicas != 1 {
		t.Errorf("lower without OnlyRaise: %+v %v", got, err)
	}
}

func TestZeroWithNothingThereCreatesNothing(t *testing.T) {
	kube := fake.NewClientset()
	got, err := New(kube).Set(context.Background(), target, change(0, 0, 0))
	if err != nil || got.Replicas != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if w := writes(kube); len(w) != 0 {
		t.Errorf("writes = %v", w)
	}
}

func TestRefusesAForeignPriorityClass(t *testing.T) {
	kube := fake.NewClientset(&schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: PriorityClass}, Value: 1000})
	_, err := New(kube).Set(context.Background(), target, change(1, 100, 64<<20))
	if !errors.Is(err, port.ErrInvalid) {
		t.Fatalf("err = %v: placeholders at priority 1000 would keep real pods out", err)
	}
}

func TestRaceGetsAConflict(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientset()
	m := New(kube)
	if _, err := m.Set(ctx, target, change(1, 100, 64<<20)); err != nil {
		t.Fatal(err)
	}
	kube.PrependReactor("update", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, conflictErr()
	})
	if _, err := m.Set(ctx, target, change(2, 100, 64<<20)); !errors.Is(err, port.ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
}

func TestValidation(t *testing.T) {
	for name, c := range map[string]Change{
		"negative":  change(-1, 100, 64<<20),
		"too many":  change(MaxReplicas+1, 100, 64<<20),
		"no cpu":    change(1, 0, 64<<20),
		"tiny mem":  change(1, 100, 1024),
		"long text": {Replicas: 1, PodCPUMillis: 1, PodMemoryBytes: 1 << 20, Reason: strings.Repeat("x", 1025)},
	} {
		if err := c.Validate(); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, p := range [][2]string{{"other", "other"}, {entity.PoolKarpenter, ""}, {entity.PoolNodeGroup, "bad/name"}} {
		if err := ValidPool(p[0], p[1]); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("ValidPool%v = %v", p, err)
		}
	}
}

func TestNameIsUniqueAndShort(t *testing.T) {
	a, b := Name(entity.PoolKarpenter, "Web_Pool"), Name(entity.PoolKarpenter, "web-pool")
	if a == b {
		t.Errorf("%s: two pools share a name", a)
	}
	long := Name(entity.PoolNodeGroup, strings.Repeat("a", 63))
	if len(long) > 63 || Name(entity.PoolNodeGroup, "x") == Name(entity.PoolKarpenter, "x") {
		t.Errorf("long = %s (%d)", long, len(long))
	}
}

func conflictErr() error {
	return apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "x", errors.New("changed"))
}

// Where GitOps made the namespace and PriorityClass, nodes-manager only
// reads them: it may not be allowed to create them.
func TestBaseMadeByGitOpsIsOnlyRead(t *testing.T) {
	never := corev1.PreemptNever
	kube := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}},
		&schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: PriorityClass}, Value: Priority, PreemptionPolicy: &never},
	)
	kube.PrependReactor("create", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, Namespace, errors.New("no"))
	})
	kube.PrependReactor("create", "priorityclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "priorityclasses"}, PriorityClass, errors.New("no"))
	})
	if _, err := New(kube).Set(context.Background(), target, change(1, 100, 64<<20)); err != nil {
		t.Fatal(err)
	}
}
