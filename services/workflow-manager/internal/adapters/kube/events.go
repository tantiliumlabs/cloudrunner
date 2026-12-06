package kube

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/argo"
)

// eventKinds are the only kinds EventsPlane manages, in apply order
// (Secrets before the EventSource that mounts them; Ingress last).
var eventKinds = []struct {
	kind string
	gvr  schema.GroupVersionResource
}{
	{"Secret", schema.GroupVersionResource{Version: "v1", Resource: "secrets"}},
	{"EventSource", schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "eventsources"}},
	{"Sensor", schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "sensors"}},
	{"Ingress", schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}},
}

// EventsPlane implements ports.EventsPlane: pipelines' Argo Events objects
// in the one shared events namespace, each labelled with its pipeline so a
// re-apply can prune what the pipeline no longer has.
type EventsPlane struct {
	namespace string
	dyn       dynamic.Interface
	core      kubernetes.Interface
}

func NewEventsPlane(cfg *rest.Config, namespace string) (*EventsPlane, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &EventsPlane{namespace: namespace, dyn: dyn, core: core}, nil
}

func pipelineSelector(pipelineID string) string {
	return labelManagedBy + "=" + managedByValue + "," + labelPipelineID + "=" + pipelineID
}

func (e *EventsPlane) ApplyEventObjects(ctx context.Context, pipelineID string, objs []map[string]interface{}) error {
	want := map[string]bool{}
	for _, k := range eventKinds {
		for _, raw := range objs {
			u := &unstructured.Unstructured{Object: raw}
			if u.GetKind() != k.kind {
				continue
			}
			// Everything this plane writes stays in its namespace and
			// carries the pipeline's label, whatever the compiler produced.
			if u.GetNamespace() != e.namespace || u.GetLabels()[labelPipelineID] != pipelineID {
				return fmt.Errorf("refusing %s %s: wrong namespace or pipeline label", u.GetKind(), u.GetName())
			}
			want[k.kind+"/"+u.GetName()] = true
			res := e.dyn.Resource(k.gvr).Namespace(e.namespace)
			existing, err := res.Get(ctx, u.GetName(), metav1.GetOptions{})
			switch {
			case apierrors.IsNotFound(err):
				_, err = res.Create(ctx, u, metav1.CreateOptions{})
			case err == nil:
				u.SetResourceVersion(existing.GetResourceVersion())
				_, err = res.Update(ctx, u, metav1.UpdateOptions{})
			}
			if err != nil {
				return argo.MapKubeErr(err)
			}
		}
	}
	return e.prune(ctx, pipelineID, want)
}

func (e *EventsPlane) DeleteEventObjects(ctx context.Context, pipelineID string) error {
	return e.prune(ctx, pipelineID, nil)
}

// prune deletes the pipeline's objects not in keep, Ingress first.
func (e *EventsPlane) prune(ctx context.Context, pipelineID string, keep map[string]bool) error {
	var errs []error
	for i := len(eventKinds) - 1; i >= 0; i-- {
		k := eventKinds[i]
		res := e.dyn.Resource(k.gvr).Namespace(e.namespace)
		list, err := res.List(ctx, metav1.ListOptions{LabelSelector: pipelineSelector(pipelineID)})
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue // Argo Events CRDs not installed: nothing to prune
			}
			errs = append(errs, err)
			continue
		}
		for _, item := range list.Items {
			if keep[k.kind+"/"+item.GetName()] {
				continue
			}
			if err := res.Delete(ctx, item.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (e *EventsPlane) ReadEventSecret(ctx context.Context, name string) (map[string][]byte, bool, error) {
	sec, err := e.core.CoreV1().Secrets(e.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return sec.Data, true, nil
}
