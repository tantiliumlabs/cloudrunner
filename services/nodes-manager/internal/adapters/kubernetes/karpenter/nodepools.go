package karpenter

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// ListNodePools returns every NodePool with node counts from its NodeClaims.
func (c *Client) ListNodePools(ctx context.Context) ([]entity.NodePool, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return nil, err
	}
	list, err := c.dyn.Resource(nodePoolGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	claims, err := c.ListNodeClaims(ctx, "")
	if err != nil {
		return nil, err
	}
	total, ready := map[string]int{}, map[string]int{}
	for _, cl := range claims {
		total[cl.NodePool]++
		if cl.Phase == "Ready" {
			ready[cl.NodePool]++
		}
	}
	pools := make([]entity.NodePool, 0, len(list.Items))
	for i := range list.Items {
		p := toNodePool(&list.Items[i])
		p.NodeCount, p.ReadyNodes = total[p.Name], ready[p.Name]
		pools = append(pools, p)
	}
	sort.Slice(pools, func(i, j int) bool { return pools[i].Name < pools[j].Name })
	return pools, nil
}

// GetNodePool returns one NodePool.
func (c *Client) GetNodePool(ctx context.Context, name string) (*entity.NodePool, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return nil, err
	}
	obj, err := c.dyn.Resource(nodePoolGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	p := toNodePool(obj)
	claims, err := c.ListNodeClaims(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, cl := range claims {
		p.NodeCount++
		if cl.Phase == "Ready" {
			p.ReadyNodes++
		}
	}
	return &p, nil
}

// CreateNodePool creates a NodePool; ErrAlreadyExists if the name is taken.
func (c *Client) CreateNodePool(ctx context.Context, p *entity.NodePool) error {
	if err := c.requireInstalled(ctx); err != nil {
		return err
	}
	_, err := c.dyn.Resource(nodePoolGVR).Create(ctx, nodePoolObject(p), metav1.CreateOptions{FieldManager: fieldManager})
	return mapErr(err)
}

// UpdateNodePool replaces the fields this API manages (server-side apply,
// so labels/annotations other tools set are kept).
func (c *Client) UpdateNodePool(ctx context.Context, p *entity.NodePool) error {
	if err := c.requireInstalled(ctx); err != nil {
		return err
	}
	if _, err := c.dyn.Resource(nodePoolGVR).Get(ctx, p.Name, metav1.GetOptions{}); err != nil {
		return mapErr(err)
	}
	_, err := c.dyn.Resource(nodePoolGVR).Apply(ctx, p.Name, nodePoolObject(p),
		metav1.ApplyOptions{FieldManager: fieldManager, Force: true})
	return mapErr(err)
}

// DeleteNodePool deletes a NodePool. Karpenter then drains and terminates
// every node it launched for it.
func (c *Client) DeleteNodePool(ctx context.Context, name string) error {
	if err := c.requireInstalled(ctx); err != nil {
		return err
	}
	return mapErr(c.dyn.Resource(nodePoolGVR).Delete(ctx, name, metav1.DeleteOptions{}))
}

// ValidateNodePool checks what the API server's CRD validation would reject
// with a less helpful message.
func ValidateNodePool(p *entity.NodePool) error {
	if p.Name == "" {
		return fmt.Errorf("name is required")
	}
	if p.NodeClassRef.Kind == "" || p.NodeClassRef.Name == "" || p.NodeClassRef.Group == "" {
		return fmt.Errorf("node_class_ref (group, kind, name) is required")
	}
	for _, r := range p.Requirements {
		if r.Key == "" || r.Operator == "" {
			return fmt.Errorf("every requirement needs a key and an operator")
		}
		switch r.Operator {
		case "In", "NotIn", "Gt", "Lt":
			if len(r.Values) == 0 {
				return fmt.Errorf("requirement %s %s needs values", r.Key, r.Operator)
			}
		case "Exists", "DoesNotExist":
		default:
			return fmt.Errorf("requirement %s: unknown operator %q", r.Key, r.Operator)
		}
	}
	for _, t := range append(append([]entity.NodePoolTaint{}, p.Taints...), p.StartupTaints...) {
		if t.Key == "" {
			return fmt.Errorf("every taint needs a key")
		}
		switch t.Effect {
		case "NoSchedule", "PreferNoSchedule", "NoExecute":
		default:
			return fmt.Errorf("taint %s: effect must be NoSchedule, PreferNoSchedule or NoExecute", t.Key)
		}
	}
	switch p.Disruption.ConsolidationPolicy {
	case "", "WhenEmpty", "WhenEmptyOrUnderutilized":
	default:
		return fmt.Errorf("consolidation_policy must be WhenEmpty or WhenEmptyOrUnderutilized")
	}
	for _, b := range p.Disruption.Budgets {
		if b.Nodes == "" {
			return fmt.Errorf("every disruption budget needs nodes (a count or a percentage)")
		}
		if (b.Schedule == "") != (b.Duration == "") {
			return fmt.Errorf("a disruption budget's schedule and duration go together")
		}
	}
	return nil
}

// --- conversion ---

func toNodePool(obj *unstructured.Unstructured) entity.NodePool {
	p := entity.NodePool{Name: obj.GetName(), CreatedAt: timePtr(obj), ManagedBy: managedBy(obj)}
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")

	if w, ok, _ := unstructured.NestedInt64(spec, "weight"); ok {
		w32 := int32(w)
		p.Weight = &w32
	}
	p.Limits = stringMap(spec["limits"])

	tmpl, _, _ := unstructured.NestedMap(spec, "template")
	p.Labels = stringMap(nested(tmpl, "metadata", "labels"))
	ts, _, _ := unstructured.NestedMap(tmpl, "spec")
	if ref, ok := ts["nodeClassRef"].(map[string]interface{}); ok {
		p.NodeClassRef = entity.NodeClassRef{Group: str(ref["group"]), Kind: str(ref["kind"]), Name: str(ref["name"])}
	}
	p.Requirements = toRequirements(ts["requirements"])
	p.Taints = toTaints(ts["taints"])
	p.StartupTaints = toTaints(ts["startupTaints"])
	p.ExpireAfter = str(ts["expireAfter"])
	p.TerminationGracePeriod = str(ts["terminationGracePeriod"])

	if d, ok := spec["disruption"].(map[string]interface{}); ok {
		p.Disruption.ConsolidationPolicy = str(d["consolidationPolicy"])
		p.Disruption.ConsolidateAfter = str(d["consolidateAfter"])
		if budgets, ok := d["budgets"].([]interface{}); ok {
			for _, b := range budgets {
				bm, ok := b.(map[string]interface{})
				if !ok {
					continue
				}
				p.Disruption.Budgets = append(p.Disruption.Budgets, entity.Budget{
					Nodes: str(bm["nodes"]), Reasons: stringSlice(bm["reasons"]),
					Schedule: str(bm["schedule"]), Duration: str(bm["duration"]),
				})
			}
		}
	}

	p.Resources = stringMap(nested(obj.Object, "status", "resources"))
	p.Conditions = conditions(obj)
	p.Ready = conditionTrue(p.Conditions, "Ready")
	return p
}

func nodePoolObject(p *entity.NodePool) *unstructured.Unstructured {
	tmplSpec := map[string]interface{}{
		"nodeClassRef": map[string]interface{}{
			"group": p.NodeClassRef.Group, "kind": p.NodeClassRef.Kind, "name": p.NodeClassRef.Name,
		},
		"requirements": fromRequirements(p.Requirements),
	}
	if len(p.Taints) > 0 {
		tmplSpec["taints"] = fromTaints(p.Taints)
	}
	if len(p.StartupTaints) > 0 {
		tmplSpec["startupTaints"] = fromTaints(p.StartupTaints)
	}
	if p.ExpireAfter != "" {
		tmplSpec["expireAfter"] = p.ExpireAfter
	}
	if p.TerminationGracePeriod != "" {
		tmplSpec["terminationGracePeriod"] = p.TerminationGracePeriod
	}
	tmpl := map[string]interface{}{"spec": tmplSpec}
	if len(p.Labels) > 0 {
		tmpl["metadata"] = map[string]interface{}{"labels": toIface(p.Labels)}
	}

	disruption := map[string]interface{}{}
	if p.Disruption.ConsolidationPolicy != "" {
		disruption["consolidationPolicy"] = p.Disruption.ConsolidationPolicy
	}
	if p.Disruption.ConsolidateAfter != "" {
		disruption["consolidateAfter"] = p.Disruption.ConsolidateAfter
	}
	if len(p.Disruption.Budgets) > 0 {
		budgets := make([]interface{}, 0, len(p.Disruption.Budgets))
		for _, b := range p.Disruption.Budgets {
			bm := map[string]interface{}{"nodes": b.Nodes}
			if len(b.Reasons) > 0 {
				bm["reasons"] = toIfaceSlice(b.Reasons)
			}
			if b.Schedule != "" {
				bm["schedule"], bm["duration"] = b.Schedule, b.Duration
			}
			budgets = append(budgets, bm)
		}
		disruption["budgets"] = budgets
	}

	spec := map[string]interface{}{"template": tmpl, "disruption": disruption}
	if p.Weight != nil {
		spec["weight"] = int64(*p.Weight)
	}
	if len(p.Limits) > 0 {
		spec["limits"] = toIface(p.Limits)
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": coreGroup + "/" + coreVersion,
		"kind":       "NodePool",
		"metadata":   map[string]interface{}{"name": p.Name},
		"spec":       spec,
	}}
}

func toRequirements(v interface{}) []entity.NodeRequirement {
	items, _ := v.([]interface{})
	out := make([]entity.NodeRequirement, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		r := entity.NodeRequirement{Key: str(m["key"]), Operator: str(m["operator"]), Values: stringSlice(m["values"])}
		if mv, ok := m["minValues"]; ok {
			if n, err := strconv.Atoi(str(mv)); err == nil {
				r.MinValues = &n
			}
		}
		out = append(out, r)
	}
	return out
}

func fromRequirements(reqs []entity.NodeRequirement) []interface{} {
	out := make([]interface{}, 0, len(reqs))
	for _, r := range reqs {
		m := map[string]interface{}{"key": r.Key, "operator": r.Operator}
		if len(r.Values) > 0 {
			m["values"] = toIfaceSlice(r.Values)
		}
		if r.MinValues != nil {
			m["minValues"] = int64(*r.MinValues)
		}
		out = append(out, m)
	}
	return out
}

func toTaints(v interface{}) []entity.NodePoolTaint {
	items, _ := v.([]interface{})
	var out []entity.NodePoolTaint
	for _, it := range items {
		if m, ok := it.(map[string]interface{}); ok {
			out = append(out, entity.NodePoolTaint{Key: str(m["key"]), Value: str(m["value"]), Effect: str(m["effect"])})
		}
	}
	return out
}

func fromTaints(taints []entity.NodePoolTaint) []interface{} {
	out := make([]interface{}, 0, len(taints))
	for _, t := range taints {
		m := map[string]interface{}{"key": t.Key, "effect": t.Effect}
		if t.Value != "" {
			m["value"] = t.Value
		}
		out = append(out, m)
	}
	return out
}

func nested(m map[string]interface{}, path ...string) interface{} {
	v, _, _ := unstructured.NestedFieldNoCopy(m, path...)
	return v
}

func stringSlice(v interface{}) []string {
	items, _ := v.([]interface{})
	var out []string
	for _, it := range items {
		out = append(out, str(it))
	}
	return out
}

func toIface(m map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func toIfaceSlice(s []string) []interface{} {
	out := make([]interface{}, 0, len(s))
	for _, v := range s {
		out = append(out, v)
	}
	return out
}
