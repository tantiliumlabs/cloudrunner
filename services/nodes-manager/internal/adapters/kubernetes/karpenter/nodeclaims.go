package karpenter

import (
	"context"
	"fmt"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Lifecycle conditions; any other condition that is True (Drifted, Empty,
// Consolidatable, DisruptionReason, ...) is reported as a disruption signal.
var lifecycleConditions = map[string]bool{"Launched": true, "Registered": true, "Initialized": true, "Ready": true}

// ListNodeClaims returns NodeClaims, optionally only one NodePool's.
func (c *Client) ListNodeClaims(ctx context.Context, nodePool string) ([]entity.NodeClaim, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return nil, err
	}
	opts := metav1.ListOptions{}
	if nodePool != "" {
		opts.LabelSelector = "karpenter.sh/nodepool=" + nodePool
	}
	list, err := c.dyn.Resource(nodeClaimGVR).List(ctx, opts)
	if err != nil {
		return nil, mapErr(err)
	}
	claims := make([]entity.NodeClaim, 0, len(list.Items))
	for i := range list.Items {
		claims = append(claims, toNodeClaim(&list.Items[i]))
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].CreatedAt.Before(claims[j].CreatedAt) })
	return claims, nil
}

// DeleteNodeClaim asks Karpenter to gracefully drain and terminate one node
// (Karpenter's finalizer does the cordon/drain before the instance goes).
func (c *Client) DeleteNodeClaim(ctx context.Context, name string) error {
	if err := c.requireInstalled(ctx); err != nil {
		return err
	}
	return mapErr(c.dyn.Resource(nodeClaimGVR).Delete(ctx, name, metav1.DeleteOptions{}))
}

// terminationTimestampAnnotation is the deadline Karpenter's termination
// controller gives a node's drain. Karpenter's own node repair sets it to
// "now" before deleting an unhealthy NodeClaim, because a dead node can't
// drain: its pods would sit in Terminating and hold the instance.
const terminationTimestampAnnotation = "karpenter.sh/nodeclaim-termination-timestamp"

// ReplaceDeadNode hands a dead node back to Karpenter the way its node
// repair does: the node's NodeClaim gets a drain deadline of now and is
// deleted, so Karpenter terminates the instance at once and launches
// capacity for any pods still waiting. Returns the NodeClaim's name, or ""
// when no NodeClaim owns the node.
func (c *Client) ReplaceDeadNode(ctx context.Context, node string) (string, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return "", err
	}
	list, err := c.dyn.Resource(nodeClaimGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", mapErr(err)
	}
	for i := range list.Items {
		obj := &list.Items[i]
		if name, _, _ := unstructured.NestedString(obj.Object, "status", "nodeName"); name != node {
			continue
		}
		if obj.GetDeletionTimestamp() != nil {
			return obj.GetName(), nil // already going
		}
		patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, terminationTimestampAnnotation, time.Now().UTC().Format(time.RFC3339))
		if _, err := c.dyn.Resource(nodeClaimGVR).Patch(ctx, obj.GetName(), types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
			return obj.GetName(), mapErr(err)
		}
		if err := c.dyn.Resource(nodeClaimGVR).Delete(ctx, obj.GetName(), metav1.DeleteOptions{}); err != nil {
			return obj.GetName(), mapErr(err)
		}
		return obj.GetName(), nil
	}
	return "", nil
}

func toNodeClaim(obj *unstructured.Unstructured) entity.NodeClaim {
	l := obj.GetLabels()
	cl := entity.NodeClaim{
		Name:         obj.GetName(),
		NodePool:     l["karpenter.sh/nodepool"],
		InstanceType: l["node.kubernetes.io/instance-type"],
		CapacityType: l["karpenter.sh/capacity-type"],
		Zone:         l["topology.kubernetes.io/zone"],
		CreatedAt:    obj.GetCreationTimestamp().Time,
	}
	cl.NodeName, _, _ = unstructured.NestedString(obj.Object, "status", "nodeName")
	cl.ProviderID, _, _ = unstructured.NestedString(obj.Object, "status", "providerID")
	cl.Capacity = stringMap(nested(obj.Object, "status", "capacity"))
	cl.Conditions = conditions(obj)
	cl.BootSeconds = bootSeconds(obj)
	for _, c := range cl.Conditions {
		if c.Status == "True" && !lifecycleConditions[c.Type] {
			cl.Disrupting = append(cl.Disrupting, c.Type)
		}
	}

	switch {
	case obj.GetDeletionTimestamp() != nil:
		cl.Phase = "Deleting"
	case conditionTrue(cl.Conditions, "Ready"):
		cl.Phase = "Ready"
	case conditionTrue(cl.Conditions, "Registered"):
		cl.Phase = "Initializing"
	case conditionTrue(cl.Conditions, "Launched"):
		cl.Phase = "Registering"
	default:
		cl.Phase = "Launching"
	}
	return cl
}

// bootSeconds is the time from the NodeClaim's creation to its Initialized
// condition turning True. Unlike Ready, Initialized doesn't go back.
func bootSeconds(obj *unstructured.Unstructured) float64 {
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, item := range raw {
		m, ok := item.(map[string]interface{})
		if !ok || str(m["type"]) != "Initialized" || str(m["status"]) != "True" {
			continue
		}
		created := obj.GetCreationTimestamp().Time
		at, err := time.Parse(time.RFC3339, str(m["lastTransitionTime"]))
		if err != nil || created.IsZero() {
			return 0
		}
		return max(0, at.Sub(created).Seconds())
	}
	return 0
}
