// Package kube reads Plimsoll's settings: the capacity.kubeopera.io
// resources in its own namespace on the management cluster. Plimsoll uses
// no other Kubernetes access and holds no kubeconfig.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// Group and version of Plimsoll's resources.
const (
	Group   = "capacity.kubeopera.io"
	Version = "v1alpha1"
)

func gvr(plural string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: Group, Version: Version, Resource: plural}
}

var (
	agentConfigs = gvr("capacityagentconfigs")
	policies     = gvr("capacitypolicies")
	headroom     = gvr("headroompools")
	profiles     = gvr("nodepoolprofiles")
	events       = gvr("demandevents")
)

// Settings reads the resources.
type Settings struct {
	dyn       dynamic.Interface
	namespace string
	now       func() time.Time
}

// NewSettings reads from namespace.
func NewSettings(dyn dynamic.Interface, namespace string) *Settings {
	return &Settings{dyn: dyn, namespace: namespace, now: time.Now}
}

type quantities struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

func (q quantities) resources() (domain.Resources, error) {
	var r domain.Resources
	if q.CPU != "" {
		v, err := resource.ParseQuantity(q.CPU)
		if err != nil {
			return r, fmt.Errorf("cpu %q: %w", q.CPU, err)
		}
		r.CPUMillis = v.MilliValue()
	}
	if q.Memory != "" {
		v, err := resource.ParseQuantity(q.Memory)
		if err != nil {
			return r, fmt.Errorf("memory %q: %w", q.Memory, err)
		}
		r.MemoryBytes = v.Value()
	}
	return r, nil
}

// Settings reads every resource.
//
// If they can't be listed, it returns zero settings (ReadAt unset) and an
// error: the caller keeps the last ones, so a kill switch that was on stays
// on. An object that doesn't parse is skipped and named in the error, with
// the rest returned. With the CRDs missing, the defaults are returned with
// Available false.
func (s *Settings) Settings(ctx context.Context) (domain.Settings, error) {
	out := domain.DefaultSettings()
	out.ReadAt = s.now()
	var bad []string

	list := func(r schema.GroupVersionResource, each func(name string, spec json.RawMessage) error) error {
		l, err := s.dyn.Resource(r).Namespace(s.namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		items := l.Items
		sort.Slice(items, func(i, j int) bool { return items[i].GetName() < items[j].GetName() })
		for _, it := range items {
			spec, _, _ := unstructured.NestedMap(it.Object, "spec")
			raw, err := json.Marshal(spec)
			if err == nil {
				err = each(it.GetName(), raw)
			}
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s/%s: %v", r.Resource, it.GetName(), err))
			}
		}
		return nil
	}

	err := list(agentConfigs, func(name string, raw json.RawMessage) error {
		if name != "default" {
			return fmt.Errorf("only the one named default is read")
		}
		var spec struct {
			Paused          bool     `json:"paused"`
			DefaultMode     string   `json:"defaultMode"`
			ExcludeClusters []string `json:"excludeClusters"`
			Freeze          []window `json:"freeze"`
		}
		if err := json.Unmarshal(raw, &spec); err != nil {
			return err
		}
		freeze, err := windows(spec.Freeze)
		if err != nil {
			return err
		}
		out.Agent = domain.AgentConfig{Paused: spec.Paused, DefaultMode: mode(spec.DefaultMode),
			ExcludeClusters: spec.ExcludeClusters, Freeze: freeze}
		return nil
	})
	if apierrors.IsNotFound(err) {
		return out, nil // the CRDs aren't installed: defaults, Observe everywhere
	}
	if err != nil {
		return domain.Settings{}, fmt.Errorf("reading %s: %w", agentConfigs.Resource, err)
	}
	out.Available = true

	errs := []error{
		list(policies, func(_ string, raw json.RawMessage) error {
			var spec struct {
				ClusterRef      string   `json:"clusterRef"`
				Mode            string   `json:"mode"`
				TenantOptIn     bool     `json:"tenantOptIn"`
				MaxNodes        int      `json:"maxNodes"`
				MaxNodesPerHour int      `json:"maxNodesPerHour"`
				MaxHourlyCost   float64  `json:"maxHourlyCost"`
				Freeze          []window `json:"freeze"`
			}
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
			if spec.MaxNodes < 0 || spec.MaxNodesPerHour < 0 || spec.MaxHourlyCost < 0 {
				return fmt.Errorf("limits can't be negative")
			}
			freeze, err := windows(spec.Freeze)
			if err != nil {
				return err
			}
			out.Policies = append(out.Policies, domain.Policy{Cluster: spec.ClusterRef, Mode: mode(spec.Mode),
				TenantOptIn: spec.TenantOptIn, MaxNodes: spec.MaxNodes, MaxNodesPerHour: spec.MaxNodesPerHour,
				MaxHourlyCost: spec.MaxHourlyCost, Freeze: freeze})
			return nil
		}),
		list(headroom, func(_ string, raw json.RawMessage) error {
			var spec struct {
				ClusterRef string     `json:"clusterRef"`
				Pool       string     `json:"pool"`
				Floor      quantities `json:"floor"`
				Burst      quantities `json:"burst"`
				Max        quantities `json:"max"`
			}
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
			h := domain.HeadroomPool{Cluster: spec.ClusterRef, Pool: spec.Pool}
			var err error
			if h.Floor, err = spec.Floor.resources(); err != nil {
				return err
			}
			if h.Burst, err = spec.Burst.resources(); err != nil {
				return err
			}
			if h.MaxHeadroom, err = spec.Max.resources(); err != nil {
				return err
			}
			out.Headroom = append(out.Headroom, h)
			return nil
		}),
		list(profiles, func(_ string, raw json.RawMessage) error {
			var spec struct {
				ClusterRef     string  `json:"clusterRef"`
				Pool           string  `json:"pool"`
				BootSeconds    float64 `json:"bootSeconds"`
				MinNodes       int     `json:"minNodes"`
				NodeHourlyCost float64 `json:"nodeHourlyCost"`
			}
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
			if spec.BootSeconds < 0 || spec.MinNodes < 0 || spec.NodeHourlyCost < 0 {
				return fmt.Errorf("values can't be negative")
			}
			out.Profiles = append(out.Profiles, domain.NodePoolProfile{Cluster: spec.ClusterRef, Pool: spec.Pool,
				BootSeconds: spec.BootSeconds, MinNodes: spec.MinNodes, NodeHourlyCost: spec.NodeHourlyCost})
			return nil
		}),
		list(events, func(name string, raw json.RawMessage) error {
			var spec struct {
				ClusterRef string     `json:"clusterRef"`
				Pool       string     `json:"pool"`
				Start      time.Time  `json:"start"`
				End        time.Time  `json:"end"`
				Extra      quantities `json:"extra"`
			}
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
			if !spec.End.After(spec.Start) {
				return fmt.Errorf("end must be after start")
			}
			extra, err := spec.Extra.resources()
			if err != nil {
				return err
			}
			out.Events = append(out.Events, domain.DemandEvent{Name: name, Cluster: spec.ClusterRef, Pool: spec.Pool,
				Start: spec.Start, End: spec.End, Extra: extra})
			return nil
		}),
	}
	for _, e := range errs {
		if e != nil {
			return domain.Settings{}, fmt.Errorf("reading settings: %w", e)
		}
	}
	if len(bad) > 0 {
		out.Invalid = bad // the Guard changes nothing while any are
		return out, fmt.Errorf("skipped settings that don't parse: %v", bad)
	}
	return out, nil
}

// Paused reads only the CapacityAgentConfig's kill switch. Missing CRDs or
// a missing config read as not paused: with no settings everything is in
// Observe anyway.
func (s *Settings) Paused(ctx context.Context, _ string) (bool, error) {
	obj, err := s.dyn.Resource(agentConfigs).Namespace(s.namespace).Get(ctx, "default", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	paused, _, err := unstructured.NestedBool(obj.Object, "spec", "paused")
	if err != nil {
		return true, fmt.Errorf("spec.paused: %w", err) // unreadable: treat as on
	}
	return paused, nil
}

type window struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

func windows(ws []window) ([]domain.Window, error) {
	out := make([]domain.Window, 0, len(ws))
	for _, w := range ws {
		if !w.End.After(w.Start) {
			return nil, fmt.Errorf("freeze window end must be after start")
		}
		out = append(out, domain.Window{Start: w.Start, End: w.End, Reason: w.Reason})
	}
	return out, nil
}

func mode(s string) domain.Mode {
	switch m := domain.Mode(s); m {
	case domain.ModeObserve, domain.ModeExpandOnly, domain.ModeAuto:
		return m
	}
	return domain.ModeObserve // unknown or empty: the safest
}
