package application

import (
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// costed: c1 caps its nodes at capPerHour an hour; general's nodes cost 1.
func costed(in GuardInput, capPerHour float64) GuardInput {
	in.Settings.Policies = []domain.Policy{{Cluster: "c1", MaxHourlyCost: capPerHour}}
	in.Settings.Profiles = []domain.NodePoolProfile{{Cluster: "c1", Pool: "general", NodeHourlyCost: 1}}
	in.ClusterPools = []domain.Pool{in.Pool}
	return in
}

func TestTheCostCapLimitsANodeGroup(t *testing.T) {
	in := guardInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 2

	// 4 nodes cost 4 of 5: room for one more.
	v := Guard(costed(in, 5))
	if v.Change == nil || v.Change.NodesAdded != 1 || v.Change.Desired != 5 || !strings.Contains(v.Reason, "cost cap is 5") {
		t.Fatalf("%+v", v)
	}
	if v := Guard(costed(in, 4)); v.Change != nil || !strings.Contains(v.Reason, "cost cap of 4 an hour is reached") {
		t.Errorf("at the cap: %+v", v)
	}
	// Room for many more: only the plan's two.
	if v := Guard(costed(in, 100)); v.Change == nil || v.Change.NodesAdded != 2 {
		t.Errorf("under the cap: %+v", v)
	}
}

func TestTheCostCapFailsClosed(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*GuardInput)
		want   string
	}{
		"this pool has no price": {func(in *GuardInput) { in.Settings.Profiles = nil }, "pool general has no price to check it with"},
		"another pool has none": {func(in *GuardInput) {
			in.ClusterPools = append(in.ClusterPools, domain.Pool{Name: "builds", Nodes: 2})
		}, "pool builds (0 of its 2 nodes priced) has nodes without a price"},
		"pools unknown": {func(in *GuardInput) { in.ClusterPools = nil }, "pools aren't known"},
	} {
		in := guardInput()
		in.Pool.Kind = "nodegroup"
		in.Caps = domain.Capabilities{NodeGroups: true}
		in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 2
		in = costed(in, 100)
		c.change(&in)
		if v := Guard(in); v.Change != nil || !strings.Contains(v.Reason, c.want) {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// An empty pool with no price costs nothing yet, so it doesn't block.
	in := guardInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 1
	in = costed(in, 100)
	in.ClusterPools = append(in.ClusterPools, domain.Pool{Name: "spike"})
	if v := Guard(in); v.Change == nil {
		t.Errorf("an empty pool without a price: %+v", v)
	}
}

func TestTheCostCapLimitsPlaceholders(t *testing.T) {
	in := guardInput()
	// Ask for 40 CPU: 8 demand + 40 needs ~9 more 3.75-CPU nodes.
	in.Plan.Placeholders = domain.Resources{CPUMillis: 40000, MemoryBytes: 8 * gib}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 9
	v := Guard(costed(in, 5))
	if v.Change == nil || v.Change.NodesAdded != 1 || !strings.Contains(v.Reason, "held to the cost cap of 5 an hour") {
		t.Fatalf("%+v", v)
	}
	// 15 CPU supply + 1 node of 3.75 - 8 demand = 10.75 CPU at most.
	if got := v.Headroom.Total().CPUMillis; got > 10750+int64(v.Headroom.Replicas) {
		t.Errorf("placeholders hold %dm, past the cap", got)
	}
	// Without a price, only the free space on the nodes there are.
	noPrice := costed(in, 5)
	noPrice.Settings.Profiles = nil
	v = Guard(noPrice)
	if v.Change == nil || v.Change.NodesAdded != 0 || !strings.Contains(v.Reason, "no price to check it with") {
		t.Fatalf("no price: %+v", v)
	}
	if got := v.Headroom.Total().CPUMillis; got > 7000+int64(v.Headroom.Replicas) {
		t.Errorf("no price: placeholders hold %dm, past the free 7 CPU", got)
	}
}

func TestAnEmptyPoolGetsOneNodeAtATime(t *testing.T) {
	in := guardInput()
	in.Pool = domain.Pool{Name: "spike", Kind: "karpenter"}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 1
	in.Plan.Placeholders = domain.Resources{CPUMillis: 6000, MemoryBytes: 8 * gib}
	v := Guard(in)
	if v.Change == nil || v.Headroom.Replicas != 1 || v.Headroom.Total().CPUMillis > domain.DefaultPlaceholder.CPUMillis ||
		!strings.Contains(v.Reason, "one node at a time") {
		t.Fatalf("%+v", v)
	}
	in.AddedLastHour = domain.DefaultMaxNodesPerHour
	if v := Guard(in); v.Change != nil {
		t.Errorf("hourly limit used up: %+v", v)
	}
}

func TestMinNodesStopsANodeGroupShrink(t *testing.T) {
	in := shrinkInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Settings.Profiles = []domain.NodePoolProfile{{Cluster: "c1", Pool: "general", MinNodes: 4}}
	if v := Guard(in); v.Change != nil || v.AskReview || !strings.Contains(v.Reason, "keeps at least 4") {
		t.Errorf("at the floor: %+v", v)
	}
	in.Settings.Profiles[0].MinNodes = 3
	if v := Guard(in); v.Change == nil || v.Change.Method != domain.MethodRemoveNode {
		t.Errorf("above the floor: %+v", v)
	}
}

func TestMinNodesStopsPlaceholdersBeingLowered(t *testing.T) {
	in := shrinkInput()
	in.Settings.Profiles = []domain.NodePoolProfile{{Cluster: "c1", Pool: "general", MinNodes: 4}}
	v := Guard(in)
	if v.Change != nil || !strings.Contains(v.Reason, "keeps at least 4") {
		t.Errorf("at the floor: %+v", v)
	}
	in.Settings.Profiles[0].MinNodes = 3
	if v := Guard(in); v.Change == nil || !v.Change.Shrink {
		t.Errorf("above the floor: %+v", v)
	}
}

func TestMinNodesInThePlan(t *testing.T) {
	in := input()
	in.Pool = domain.Pool{Name: "general", Kind: "karpenter", Nodes: 8, SchedulableNodes: 8,
		Allocatable: domain.Resources{CPUMillis: 32000, MemoryBytes: 128 * gib},
		System:      domain.Resources{CPUMillis: 2000, MemoryBytes: 8 * gib},
		Demand:      domain.Resources{CPUMillis: 4000, MemoryBytes: 10 * gib}}
	in.CPU = flat(4000, 4100, 4200)
	in.Memory = flat(float64(10*gib), float64(10*gib+gib/2), float64(11*gib))
	p := MakePlan(in)
	if p.Action != domain.ActionShrink || p.NodesDelta > -4 {
		t.Fatalf("without a floor: %s %d %v", p.Action, p.NodesDelta, p.Reasons)
	}
	in.MinNodes = 5
	if p := MakePlan(in); p.Action != domain.ActionShrink || p.NodesDelta != -3 || !strings.Contains(strings.Join(p.Reasons, "; "), "keeps at least 5") {
		t.Errorf("floor 5: %s %d %v", p.Action, p.NodesDelta, p.Reasons)
	}
	in.MinNodes = 8
	if p := MakePlan(in); p.Action != domain.ActionNone || !strings.Contains(strings.Join(p.Reasons, "; "), "keeps at least 8") {
		t.Errorf("floor 8: %s %d %v", p.Action, p.NodesDelta, p.Reasons)
	}
}
