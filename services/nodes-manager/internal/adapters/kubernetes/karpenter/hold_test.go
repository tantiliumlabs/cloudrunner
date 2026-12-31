package karpenter

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func budgetsOf(t *testing.T, c *Client, name string) []any {
	t.Helper()
	obj, err := c.dyn.Resource(nodePoolGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := unstructured.NestedSlice(obj.Object, "spec", "disruption", "budgets")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func poolWithBudget(name string) *unstructured.Unstructured {
	p := pool(name)
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{"nodes": "1"}}, "spec", "disruption", "budgets")
	return p
}

func TestHoldAddsAnExpiringBudgetAndReleaseRestoresThePool(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t, true, poolWithBudget("general"))
	before := budgetsOf(t, c, "general")
	now := time.Date(2026, 12, 16, 17, 4, 30, 0, time.UTC)

	until, err := c.HoldConsolidation(ctx, "general", now, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if until.Before(now.Add(2*time.Hour)) || until.After(now.Add(2*time.Hour+time.Minute)) {
		t.Errorf("until %v", until)
	}
	want := map[string]any{"nodes": "0", "reasons": []any{"Empty", "Underutilized"}, "schedule": "4 17 16 12 *", "duration": "121m"}
	if b := budgetsOf(t, c, "general"); len(b) != 2 || !reflect.DeepEqual(b[1], want) || !reflect.DeepEqual(b[0], before[0]) {
		t.Fatalf("budgets %v", b)
	}

	// Renewed early: left alone. Renewed late: replaced, not stacked.
	if u, err := c.HoldConsolidation(ctx, "general", now.Add(30*time.Minute), 2*time.Hour); err != nil || !u.Equal(until) {
		t.Errorf("early renewal: %v %v", u, err)
	}
	if u, err := c.HoldConsolidation(ctx, "general", now.Add(90*time.Minute), 2*time.Hour); err != nil || !u.After(until) {
		t.Errorf("late renewal: %v %v", u, err)
	}
	if b := budgetsOf(t, c, "general"); len(b) != 2 {
		t.Errorf("budgets stacked: %v", b)
	}

	if ok, err := c.ReleaseConsolidation(ctx, "general"); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if b := budgetsOf(t, c, "general"); !reflect.DeepEqual(b, before) {
		t.Errorf("after release %v, want %v", b, before)
	}
	if ok, err := c.ReleaseConsolidation(ctx, "general"); err != nil || ok {
		t.Errorf("second release: %v %v", ok, err)
	}
}

func TestHoldRefusesBudgetsAnotherToolApplies(t *testing.T) {
	p := poolWithBudget("general")
	p.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kustomize-controller", Operation: metav1.ManagedFieldsOperationApply,
		FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:disruption":{"f:budgets":{}}}}`)}})
	if got := budgetsOwner(p); got != "kustomize-controller" {
		t.Errorf("owner %q", got)
	}
	_, err := fakeClient(t, true, p).HoldConsolidation(context.Background(), "general", time.Now(), time.Hour)
	if !errors.Is(err, ErrBudgetsOwned) || !strings.Contains(err.Error(), "kustomize-controller") {
		t.Errorf("err %v", err)
	}
	// Flux owning the rest of the pool is fine.
	p.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kustomize-controller", Operation: metav1.ManagedFieldsOperationApply,
		FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:limits":{},"f:disruption":{"f:consolidateAfter":{}}}}`)}})
	if got := budgetsOwner(p); got != "" {
		t.Errorf("owner %q", got)
	}
}

func TestHoldLengthIsBounded(t *testing.T) {
	c := fakeClient(t, true, pool("general"))
	for _, d := range []time.Duration{0, MaxHold + time.Minute} {
		if _, err := c.HoldConsolidation(context.Background(), "general", time.Now(), d); err == nil {
			t.Errorf("%s was accepted", d)
		}
	}
	if _, err := c.HoldConsolidation(context.Background(), "nope", time.Now(), time.Hour); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing pool: %v", err)
	}
}
