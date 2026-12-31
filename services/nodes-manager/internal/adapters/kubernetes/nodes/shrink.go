package nodes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

const (
	// caScaleDownDisabled keeps the Cluster Autoscaler from removing a node.
	caScaleDownDisabled = "cluster-autoscaler.kubernetes.io/scale-down-disabled"
	// holdUntil marks scaleDownDisabled as ours, and when it ends. The
	// autoscaler's annotation has no expiry, so ReleaseExpiredHolds ends it.
	holdUntil = "capacity.kubeopera.io/scale-down-hold-until"
	// removingAnnotation marks a node being drained to be removed, so a
	// removal cut off by a restart is picked up by the next one.
	removingAnnotation = "capacity.kubeopera.io/removing"
)

// HoldScaleDown keeps the Cluster Autoscaler from removing a node group's
// nodes until about now+d. Nodes someone else protected are left alone, as
// are nodes whose hold still has half of d left. It returns when the
// shortest hold ends. Nodes that join later are held by the next call.
func (i *Inspector) HoldScaleDown(ctx context.Context, group string, groups map[string]string, now time.Time, d time.Duration) (time.Time, error) {
	list, err := i.groupNodes(ctx, group, groups)
	if err != nil {
		return time.Time{}, err
	}
	until := now.UTC().Add(d).Truncate(time.Second)
	first := until
	for _, n := range list {
		old, ours := n.Annotations[holdUntil]
		if n.Annotations[caScaleDownDisabled] == "true" && !ours {
			continue
		}
		if t, err := time.Parse(time.RFC3339, old); err == nil && n.Annotations[caScaleDownDisabled] == "true" && t.Sub(now) >= d/2 {
			if t.Before(first) {
				first = t
			}
			continue
		}
		if err := i.annotate(ctx, n.Name, fmt.Sprintf(`{%q:"true",%q:%q}`, caScaleDownDisabled, holdUntil, until.Format(time.RFC3339))); err != nil && !errors.Is(err, port.ErrNodeNotFound) {
			return time.Time{}, err
		}
	}
	return first, nil
}

// ReleaseScaleDown ends a node group's hold, and says whether there was one.
func (i *Inspector) ReleaseScaleDown(ctx context.Context, group string, groups map[string]string) (bool, error) {
	list, err := i.groupNodes(ctx, group, groups)
	if err != nil {
		return false, err
	}
	return i.release(ctx, list, func(string) bool { return true })
}

// ReleaseExpiredHolds ends every hold on the cluster that has run out (or
// can't be read), so a caller that stopped doesn't keep nodes forever.
func (i *Inspector) ReleaseExpiredHolds(ctx context.Context, now time.Time) (bool, error) {
	list, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return false, fmt.Errorf("list nodes: %w", err)
	}
	all := make([]*corev1.Node, 0, len(list.Items))
	for idx := range list.Items {
		all = append(all, &list.Items[idx])
	}
	return i.release(ctx, all, func(until string) bool {
		t, err := time.Parse(time.RFC3339, until)
		return err != nil || !now.Before(t)
	})
}

func (i *Inspector) release(ctx context.Context, list []*corev1.Node, ended func(until string) bool) (bool, error) {
	released := false
	var errs []error
	for _, n := range list {
		until, ours := n.Annotations[holdUntil]
		if !ours || !ended(until) {
			continue
		}
		if err := i.annotate(ctx, n.Name, fmt.Sprintf(`{%q:null,%q:null}`, caScaleDownDisabled, holdUntil)); err != nil && !errors.Is(err, port.ErrNodeNotFound) {
			errs = append(errs, fmt.Errorf("%s: %w", n.Name, err))
			continue
		}
		released = true
	}
	return released, errors.Join(errs...)
}

// MarkRemoving records (or clears) that a node is being drained to be removed.
func (i *Inspector) MarkRemoving(ctx context.Context, node string, on bool) error {
	v := "null"
	if on {
		v = `"true"`
	}
	return i.annotate(ctx, node, fmt.Sprintf(`{%q:%s}`, removingAnnotation, v))
}

func (i *Inspector) annotate(ctx context.Context, node, annotations string) error {
	_, err := i.kube.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType,
		[]byte(`{"metadata":{"annotations":`+annotations+`}}`), metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return port.ErrNodeNotFound
	}
	return err
}

func (i *Inspector) groupNodes(ctx context.Context, group string, groups map[string]string) ([]*corev1.Node, error) {
	list, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	var out []*corev1.Node
	for idx := range list.Items {
		n := &list.Items[idx]
		if k := poolOf(n, groups); k.kind == entity.PoolNodeGroup && k.name == group && !isControlPlane(roles(n)) {
			out = append(out, n)
		}
	}
	return out, nil
}

// RemovalCandidates lists a node group's nodes in the order to try removing
// them: one already being removed first, then the least used. Nodes that
// someone cordoned, that aren't Ready, or whose pods wouldn't fit on the
// group's other nodes are left out.
func (i *Inspector) RemovalCandidates(ctx context.Context, group string, groups map[string]string) ([]entity.RemovalCandidate, error) {
	list, err := i.groupNodes(ctx, group, groups)
	if err != nil {
		return nil, err
	}
	pods, err := i.kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	used, moves := map[string]entity.ResourceVector{}, map[string][]entity.ResourceVector{}
	for idx := range pods.Items {
		p := &pods.Items[idx]
		// Placeholders give way to any pod, so they neither take room nor
		// need it.
		if p.Spec.NodeName == "" || finished(p) || p.Labels[entity.HeadroomLabel] == "true" {
			continue
		}
		r := requestOf(p)
		u := used[p.Spec.NodeName]
		u.Add(r)
		used[p.Spec.NodeName] = u
		if !isMirror(p) && !ownedByDaemonSet(p) {
			moves[p.Spec.NodeName] = append(moves[p.Spec.NodeName], r)
		}
	}
	free := func(n *corev1.Node) entity.ResourceVector {
		u := used[n.Name]
		return entity.ResourceVector{
			CPUMillis:   qty(n.Status.Allocatable, corev1.ResourceCPU, true) - u.CPUMillis,
			MemoryBytes: qty(n.Status.Allocatable, corev1.ResourceMemory, false) - u.MemoryBytes,
			Pods:        qty(n.Status.Allocatable, corev1.ResourcePods, false) - u.Pods,
		}
	}
	type scored struct {
		entity.RemovalCandidate
		cpu int64
	}
	var out []scored
	for _, n := range list {
		removing := n.Annotations[removingAnnotation] == "true" && n.Spec.Unschedulable
		id := instanceID(n.Spec.ProviderID)
		if id == "" || (!removing && (n.Spec.Unschedulable || !nodeReady(n))) {
			continue
		}
		var room []entity.ResourceVector
		for _, o := range list {
			if o.Name != n.Name && nodeReady(o) && !o.Spec.Unschedulable {
				room = append(room, free(o))
			}
		}
		if !fits(moves[n.Name], room) {
			continue
		}
		var cpu int64
		for _, m := range moves[n.Name] {
			cpu += m.CPUMillis
		}
		out = append(out, scored{entity.RemovalCandidate{Node: n.Name, InstanceID: id, Removing: removing}, cpu})
	}
	slices.SortStableFunc(out, func(a, b scored) int {
		if a.Removing != b.Removing {
			if a.Removing {
				return -1
			}
			return 1
		}
		return int(a.cpu - b.cpu)
	})
	res := make([]entity.RemovalCandidate, 0, len(out))
	for _, s := range out {
		res = append(res, s.RemovalCandidate)
	}
	return res, nil
}

// fits places pods on room, biggest first, each on the first node it fits.
// It looks at requests only; affinity and the like can still leave a pod
// pending, which the caller watches for.
func fits(pods, room []entity.ResourceVector) bool {
	pods = slices.Clone(pods)
	slices.SortFunc(pods, func(a, b entity.ResourceVector) int {
		if a.MemoryBytes != b.MemoryBytes {
			if a.MemoryBytes > b.MemoryBytes {
				return -1
			}
			return 1
		}
		return int(b.CPUMillis - a.CPUMillis)
	})
next:
	for _, p := range pods {
		for i := range room {
			r := &room[i]
			if p.CPUMillis <= r.CPUMillis && p.MemoryBytes <= r.MemoryBytes && r.Pods >= 1 {
				r.CPUMillis -= p.CPUMillis
				r.MemoryBytes -= p.MemoryBytes
				r.Pods--
				continue next
			}
		}
		return false
	}
	return true
}

// Capabilities says what the cluster can do, or why that isn't known.
func (i *Inspector) Capabilities(ctx context.Context, in CapacityInput) (entity.ClusterCapabilities, error) {
	list, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return entity.ClusterCapabilities{}, fmt.Errorf("list nodes: %w", err)
	}
	var errs []error
	c, _ := i.capabilities(ctx, in, list.Items, nil, false, func(format string, a ...any) {
		errs = append(errs, fmt.Errorf(format, a...))
	})
	return c, errors.Join(errs...)
}
