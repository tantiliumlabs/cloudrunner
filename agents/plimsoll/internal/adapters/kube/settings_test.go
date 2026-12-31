package kube

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

func obj(kind, name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/" + Version, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": "plimsoll"},
		"spec":     spec,
	}}
}

func fake(objs ...runtime.Object) *Settings {
	lists := map[schema.GroupVersionResource]string{
		agentConfigs: "CapacityAgentConfigList", policies: "CapacityPolicyList", headroom: "HeadroomPoolList",
		profiles: "NodePoolProfileList", events: "DemandEventList",
	}
	return NewSettings(fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...), "plimsoll")
}

func TestReadsEveryKind(t *testing.T) {
	s := fake(
		obj("CapacityAgentConfig", "default", map[string]any{"paused": true, "defaultMode": "ExpandOnly", "excludeClusters": []any{"lab"}}),
		obj("CapacityPolicy", "shop", map[string]any{"clusterRef": "t1", "mode": "Auto", "tenantOptIn": true, "maxNodes": int64(12), "maxHourlyCost": 2.5}),
		obj("HeadroomPool", "general", map[string]any{"clusterRef": "host", "pool": "general",
			"floor": map[string]any{"cpu": "500m", "memory": "1Gi"}, "burst": map[string]any{"cpu": "1"}, "max": map[string]any{"memory": "8Gi"}}),
		obj("NodePoolProfile", "general", map[string]any{"clusterRef": "host", "pool": "general", "bootSeconds": int64(240),
			"minNodes": int64(3), "nodeHourlyCost": 0.0464}),
		obj("DemandEvent", "launch", map[string]any{"clusterRef": "host", "pool": "general",
			"start": "2026-12-20T09:00:00Z", "end": "2026-12-20T12:00:00Z", "extra": map[string]any{"cpu": "4", "memory": "8Gi"}}),
	)
	got, err := s.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	k := domain.PoolKey{Cluster: "host", Pool: "general"}
	h, ev := got.HeadroomFor(k), got.EventsFor(k)
	switch {
	case !got.Available || !got.Agent.Paused || got.Agent.DefaultMode != domain.ModeExpandOnly || !got.Excluded("lab"):
		t.Errorf("agent %+v", got.Agent)
	case len(got.Policies) != 1 || got.Policies[0].MaxNodes != 12 || !got.Policies[0].TenantOptIn || got.Policies[0].MaxHourlyCost != 2.5:
		t.Errorf("policies %+v", got.Policies)
	case h.Floor.CPUMillis != 500 || h.Floor.MemoryBytes != 1<<30 || h.Burst.CPUMillis != 1000 || h.MaxHeadroom.MemoryBytes != 8<<30:
		t.Errorf("headroom %+v", h)
	case got.ProfileFor(k).BootSeconds != 240 || got.ProfileFor(k).MinNodes != 3 || got.ProfileFor(k).NodeHourlyCost != 0.0464:
		t.Errorf("profiles %+v", got.Profiles)
	case len(ev) != 1 || ev[0].Name != "launch" || ev[0].Extra.CPUMillis != 4000 || !ev[0].Start.Equal(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)):
		t.Errorf("events %+v", ev)
	}
}

func TestNothingThereMeansObserve(t *testing.T) {
	got, err := fake().Settings(context.Background())
	if err != nil || got.Agent.DefaultMode != domain.ModeObserve || got.Agent.Paused {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestBadObjectsAreSkippedNotFatal(t *testing.T) {
	s := fake(
		obj("CapacityAgentConfig", "default", map[string]any{"defaultMode": "Turbo"}), // unknown mode
		obj("CapacityAgentConfig", "other", map[string]any{"paused": true}),           // not the default
		obj("HeadroomPool", "bad", map[string]any{"clusterRef": "host", "pool": "x", "floor": map[string]any{"cpu": "lots"}}),
		obj("HeadroomPool", "good", map[string]any{"clusterRef": "host", "pool": "y", "floor": map[string]any{"cpu": "2"}}),
		obj("DemandEvent", "backwards", map[string]any{"clusterRef": "host", "pool": "y",
			"start": "2026-12-20T12:00:00Z", "end": "2026-12-20T09:00:00Z"}),
	)
	got, err := s.Settings(context.Background())
	if err == nil || !strings.Contains(err.Error(), "headroompools/bad") || !strings.Contains(err.Error(), "demandevents/backwards") {
		t.Fatalf("err %v", err)
	}
	if got.ReadAt.IsZero() || got.Agent.Paused || got.Agent.DefaultMode != domain.ModeObserve {
		t.Errorf("the rest must still be used, safely: %+v", got.Agent)
	}
	if len(got.Headroom) != 1 || got.Headroom[0].Pool != "y" || len(got.Events) != 0 {
		t.Errorf("headroom %+v events %+v", got.Headroom, got.Events)
	}
}

func TestABadObjectStopsEveryChange(t *testing.T) {
	s := fake(
		obj("CapacityAgentConfig", "default", map[string]any{"defaultMode": "ExpandOnly"}),
		obj("CapacityPolicy", "dev", map[string]any{"clusterRef": "host", "mode": "Observe", "maxNodes": int64(-1)}),
		obj("NodePoolProfile", "cheap", map[string]any{"clusterRef": "host", "pool": "x", "nodeHourlyCost": -1.0}),
		obj("CapacityPolicy", "broke", map[string]any{"clusterRef": "other", "maxHourlyCost": -3.0}),
	)
	got, err := s.Settings(context.Background())
	if err == nil || len(got.Invalid) != 3 || !strings.Contains(strings.Join(got.Invalid, " "), "capacitypolicies/dev") ||
		!strings.Contains(strings.Join(got.Invalid, " "), "nodepoolprofiles/cheap") || !strings.Contains(strings.Join(got.Invalid, " "), "capacitypolicies/broke") {
		t.Fatalf("invalid %v err %v: a broken policy could be the one that says Observe", got.Invalid, err)
	}
}

func TestFreezeWindowsAndHourlyLimit(t *testing.T) {
	s := fake(
		obj("CapacityAgentConfig", "default", map[string]any{"freeze": []any{
			map[string]any{"start": "2026-12-24T00:00:00Z", "end": "2026-12-27T00:00:00Z", "reason": "holidays"}}}),
		obj("CapacityPolicy", "dev", map[string]any{"clusterRef": "host", "maxNodesPerHour": int64(4), "freeze": []any{
			map[string]any{"start": "2026-12-15T09:00:00Z", "end": "2026-12-15T10:00:00Z"}}}),
	)
	got, err := s.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p := got.PolicyFor("host"); p.MaxNodesPerHour != 4 || len(p.Freeze) != 1 {
		t.Errorf("policy %+v", p)
	}
	if w, ok := got.FrozenAt("host", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)); !ok || w.Reason != "holidays" {
		t.Errorf("holidays: %+v %v", w, ok)
	}
	if _, ok := got.FrozenAt("host", time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)); !ok {
		t.Error("the cluster's own window")
	}
	if _, ok := got.FrozenAt("other", time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)); ok {
		t.Error("another cluster's window")
	}
}

func TestPausedReadsOnlyTheSwitch(t *testing.T) {
	ctx := context.Background()
	if p, err := fake().Paused(ctx, "host"); p || err != nil {
		t.Errorf("no config: %v %v", p, err)
	}
	if p, err := fake(obj("CapacityAgentConfig", "default", map[string]any{"paused": true})).Paused(ctx, "host"); !p || err != nil {
		t.Errorf("paused: %v %v", p, err)
	}
	if p, err := fake(obj("CapacityAgentConfig", "default", map[string]any{"paused": "yes"})).Paused(ctx, "host"); !p || err == nil {
		t.Errorf("unreadable must read as paused: %v %v", p, err)
	}
}
