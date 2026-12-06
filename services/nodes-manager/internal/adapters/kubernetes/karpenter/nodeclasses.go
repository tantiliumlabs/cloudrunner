package karpenter

import (
	"context"
	"fmt"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// NodeClasses are provider-specific (EC2NodeClass, AKSNodeClass, ...), so
// their spec is passed through as-is and validated by the provider's CRD.

// ListNodeClasses returns every NodeClass of every kind the cluster serves.
func (c *Client) ListNodeClasses(ctx context.Context) ([]entity.KarpenterNodeClass, error) {
	if err := c.requireInstalled(ctx); err != nil {
		return nil, err
	}
	out := []entity.KarpenterNodeClass{}
	for _, k := range c.Status(ctx, false).NodeClassKinds {
		gvr, kind, err := c.nodeClassGVR(ctx, k.Kind)
		if err != nil {
			return nil, err
		}
		list, err := c.dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", k.Kind, mapErr(err))
		}
		for i := range list.Items {
			out = append(out, toNodeClass(&list.Items[i], kind))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// GetNodeClass returns one NodeClass.
func (c *Client) GetNodeClass(ctx context.Context, kind, name string) (*entity.KarpenterNodeClass, error) {
	gvr, k, err := c.nodeClassGVR(ctx, kind)
	if err != nil {
		return nil, err
	}
	obj, err := c.dyn.Resource(gvr).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	nc := toNodeClass(obj, k)
	return &nc, nil
}

// CreateNodeClass creates a NodeClass; ErrAlreadyExists if the name is taken.
func (c *Client) CreateNodeClass(ctx context.Context, kind, name string, spec map[string]interface{}) error {
	gvr, k, err := c.nodeClassGVR(ctx, kind)
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(gvr).Create(ctx, nodeClassObject(k, name, spec), metav1.CreateOptions{FieldManager: fieldManager})
	return mapErr(err)
}

// UpdateNodeClass replaces a NodeClass's spec (server-side apply).
func (c *Client) UpdateNodeClass(ctx context.Context, kind, name string, spec map[string]interface{}) error {
	gvr, k, err := c.nodeClassGVR(ctx, kind)
	if err != nil {
		return err
	}
	if _, err := c.dyn.Resource(gvr).Get(ctx, name, metav1.GetOptions{}); err != nil {
		return mapErr(err)
	}
	_, err = c.dyn.Resource(gvr).Apply(ctx, name, nodeClassObject(k, name, spec),
		metav1.ApplyOptions{FieldManager: fieldManager, Force: true})
	return mapErr(err)
}

// DeleteNodeClass deletes a NodeClass. Karpenter blocks this (finalizer)
// while a NodeClaim still uses it.
func (c *Client) DeleteNodeClass(ctx context.Context, kind, name string) error {
	gvr, _, err := c.nodeClassGVR(ctx, kind)
	if err != nil {
		return err
	}
	return mapErr(c.dyn.Resource(gvr).Delete(ctx, name, metav1.DeleteOptions{}))
}

func toNodeClass(obj *unstructured.Unstructured, k entity.NodeClassKind) entity.KarpenterNodeClass {
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	nc := entity.KarpenterNodeClass{
		Group: k.Group, Version: k.Version, Kind: k.Kind, Name: obj.GetName(),
		Spec: spec, ManagedBy: managedBy(obj), Conditions: conditions(obj), CreatedAt: timePtr(obj),
	}
	nc.Ready = conditionTrue(nc.Conditions, "Ready")
	return nc
}

func nodeClassObject(k entity.NodeClassKind, name string, spec map[string]interface{}) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": k.Group + "/" + k.Version,
		"kind":       k.Kind,
		"metadata":   map[string]interface{}{"name": name},
		"spec":       spec,
	}}
}
