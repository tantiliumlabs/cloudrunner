package karpenter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A consolidation hold is a disruption budget of nodes "0" for Empty and
// Underutilized, added beside the pool's own budgets: Karpenter applies the
// strictest active one. Drift and expiry carry on, since they replace nodes
// rather than remove capacity.
//
// It ends by itself. A budget is active for its duration from each time its
// schedule fires, and this one's schedule is the minute the hold began, so
// if the caller stops, consolidation resumes when the hold runs out. (The
// schedule would fire again in a year; every later change drops a hold that
// has ended.)

// holdAnnotation records the hold's budget, so it can be told from the
// pool's own.
const holdAnnotation = "capacity.kubeopera.io/consolidation-hold"

// MaxHold bounds one hold.
const MaxHold = 24 * time.Hour

var (
	// ErrBudgetsOwned: another tool applies the pool's disruption budgets
	// and would put them back.
	ErrBudgetsOwned = errors.New("the pool's disruption budgets are owned by another tool")
	// ErrConflict: the pool changed while it was being changed.
	ErrConflict = errors.New("the pool changed at the same time; try again")
)

type hold struct {
	Schedule string    `json:"schedule"`
	Duration string    `json:"duration"`
	Until    time.Time `json:"until"`
}

// HoldConsolidation stops Karpenter from removing the pool's nodes until
// about now+d, and returns when the hold ends. A hold that still has at
// least half of d left is kept as it is, so it can be renewed every few
// minutes without rewriting the pool each time.
func (c *Client) HoldConsolidation(ctx context.Context, pool string, now time.Time, d time.Duration) (time.Time, error) {
	if d < time.Minute || d > MaxHold {
		return time.Time{}, fmt.Errorf("a hold lasts between a minute and %s", MaxHold)
	}
	obj, err := c.poolForBudgets(ctx, pool)
	if err != nil {
		return time.Time{}, err
	}
	if h, ok := holdOf(obj); ok && hasBudget(obj, h) && h.Until.Sub(now) >= d/2 {
		return h.Until, nil
	}
	start := now.UTC().Truncate(time.Minute)
	// Rounded up: the hold covers all of d from now.
	minutes := int((now.Add(d).Sub(start) + time.Minute - 1) / time.Minute)
	h := hold{
		Schedule: fmt.Sprintf("%d %d %d %d *", start.Minute(), start.Hour(), start.Day(), int(start.Month())),
		Duration: fmt.Sprintf("%dm", minutes),
		Until:    start.Add(time.Duration(minutes) * time.Minute),
	}
	if err := setHold(obj, &h); err != nil {
		return time.Time{}, err
	}
	return h.Until, c.updatePool(ctx, obj)
}

// ReleaseConsolidation ends the pool's hold. With none, it writes nothing
// and returns false.
func (c *Client) ReleaseConsolidation(ctx context.Context, pool string) (bool, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return false, err
	}
	obj, err := c.dyn.Resource(nodePoolGVR).Get(ctx, pool, metav1.GetOptions{})
	if err != nil {
		return false, mapErr(err)
	}
	if _, ok := obj.GetAnnotations()[holdAnnotation]; !ok {
		return false, nil
	}
	if err := setHold(obj, nil); err != nil {
		return false, err
	}
	return true, c.updatePool(ctx, obj)
}

func (c *Client) poolForBudgets(ctx context.Context, pool string) (*unstructured.Unstructured, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return nil, err
	}
	obj, err := c.dyn.Resource(nodePoolGVR).Get(ctx, pool, metav1.GetOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	if owner := budgetsOwner(obj); owner != "" {
		return nil, fmt.Errorf("%w: %s applies spec.disruption.budgets of NodePool %s and would undo a hold; remove budgets from its manifest", ErrBudgetsOwned, owner, pool)
	}
	return obj, nil
}

// updatePool writes obj back as read (its resourceVersion makes a racing
// writer a conflict), touching nothing but what the caller changed.
func (c *Client) updatePool(ctx context.Context, obj *unstructured.Unstructured) error {
	_, err := c.dyn.Resource(nodePoolGVR).Update(ctx, obj, metav1.UpdateOptions{FieldManager: fieldManager})
	if apierrors.IsConflict(err) {
		return ErrConflict
	}
	return mapErr(err)
}

// budgetsOwner names the tool that server-side applies the pool's budgets
// (Flux, Argo CD): its next sync would put them back.
func budgetsOwner(obj *unstructured.Unstructured) string {
	for _, f := range obj.GetManagedFields() {
		if f.Operation != metav1.ManagedFieldsOperationApply || f.Manager == fieldManager || f.FieldsV1 == nil {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(f.FieldsV1.GetRawBytes(), &fields) != nil {
			continue
		}
		if _, ok, _ := unstructured.NestedFieldNoCopy(fields, "f:spec", "f:disruption", "f:budgets"); ok {
			return f.Manager
		}
	}
	return ""
}

func holdOf(obj *unstructured.Unstructured) (hold, bool) {
	var h hold
	raw := obj.GetAnnotations()[holdAnnotation]
	if raw == "" || json.Unmarshal([]byte(raw), &h) != nil {
		return hold{}, false
	}
	return h, true
}

func (h hold) is(budget any) bool {
	b, ok := budget.(map[string]any)
	return ok && str(b["nodes"]) == "0" && str(b["schedule"]) == h.Schedule && normalDuration(str(b["duration"])) == normalDuration(h.Duration)
}

// normalDuration: "90m" and "1h30m0s" are the same.
func normalDuration(s string) string {
	if d, err := time.ParseDuration(strings.TrimSpace(s)); err == nil {
		return d.String()
	}
	return s
}

func hasBudget(obj *unstructured.Unstructured, h hold) bool {
	budgets, _, _ := unstructured.NestedSlice(obj.Object, "spec", "disruption", "budgets")
	for _, b := range budgets {
		if h.is(b) {
			return true
		}
	}
	return false
}

// setHold replaces the pool's hold with next (nil: none), keeping the
// pool's own budgets.
func setHold(obj *unstructured.Unstructured, next *hold) error {
	budgets, _, err := unstructured.NestedSlice(obj.Object, "spec", "disruption", "budgets")
	if err != nil {
		return fmt.Errorf("reading the pool's budgets: %w", err)
	}
	old, had := holdOf(obj)
	kept := make([]any, 0, len(budgets)+1)
	for _, b := range budgets {
		if !had || !old.is(b) {
			kept = append(kept, b)
		}
	}
	notes := obj.GetAnnotations()
	if notes == nil {
		notes = map[string]string{}
	}
	delete(notes, holdAnnotation)
	if next != nil {
		if len(kept) == 0 {
			// With no budgets Karpenter allows 10%. Adding one would end
			// that default for drift, so it is written out.
			kept = append(kept, map[string]any{"nodes": "10%"})
		}
		kept = append(kept, map[string]any{
			"nodes": "0", "reasons": []any{"Empty", "Underutilized"},
			"schedule": next.Schedule, "duration": next.Duration,
		})
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		notes[holdAnnotation] = string(raw)
	}
	obj.SetAnnotations(notes)
	if len(kept) == 0 {
		unstructured.RemoveNestedField(obj.Object, "spec", "disruption", "budgets")
		return nil
	}
	return unstructured.SetNestedSlice(obj.Object, kept, "spec", "disruption", "budgets")
}
