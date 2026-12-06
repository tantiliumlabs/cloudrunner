package cloudspace

import (
	"errors"
	"reflect"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestApplyDefaultsFillsOnlyEmptyFields(t *testing.T) {
	cs := &CloudSpace{Provider: "gcp"}
	cs.ApplyDefaults()
	if cs.Provider != "gcp" || cs.BudgetCurrency != "GBP" || cs.BudgetMode != "alert" {
		t.Fatalf("unexpected defaults: %+v", cs)
	}
	if !reflect.DeepEqual(cs.BudgetAlertPcts, []int{80, 100}) {
		t.Fatalf("alert pcts = %v", cs.BudgetAlertPcts)
	}
	if cs.Region != "" || cs.BudgetCapCents != nil {
		t.Fatalf("region and cap must stay unset: %+v", cs)
	}
}

func TestEmptyPatchChangesNothing(t *testing.T) {
	cs := &CloudSpace{SpaceName: "prod"}
	cs.ApplyDefaults()
	before := *cs
	p := SettingsPatch{}
	if !p.IsEmpty() {
		t.Fatal("zero patch should be empty")
	}
	if err := p.Apply(cs); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, *cs) {
		t.Fatalf("empty patch changed the cloudspace: %+v -> %+v", before, *cs)
	}
}

func TestApplyValidPatch(t *testing.T) {
	cs := &CloudSpace{}
	cs.ApplyDefaults()
	err := SettingsPatch{
		Region:                    ptr("eu-west-2"),
		BudgetCapCents:            ptr(int64(60000)),
		BudgetMode:                ptr("pause_previews"),
		BudgetAlertPcts:           []int{100, 80, 80, 50},
		ReportHourlyRateCents:     ptr(int64(7500)),
		ReportManualDeployMinutes: ptr(9),
	}.Apply(cs)
	if err != nil {
		t.Fatal(err)
	}
	if cs.Region != "eu-west-2" || *cs.BudgetCapCents != 60000 || cs.BudgetMode != "pause_previews" {
		t.Fatalf("patch not applied: %+v", cs)
	}
	if !reflect.DeepEqual(cs.BudgetAlertPcts, []int{50, 80, 100}) {
		t.Fatalf("alert pcts should be sorted and de-duplicated, got %v", cs.BudgetAlertPcts)
	}
	if *cs.ReportHourlyRateCents != 7500 || *cs.ReportManualDeployMinutes != 9 || cs.ReportManualIncidentMinutes != nil {
		t.Fatalf("report settings wrong: %+v", cs)
	}
}

func TestClearBudgetCap(t *testing.T) {
	cs := &CloudSpace{BudgetCapCents: ptr(int64(500))}
	if err := (SettingsPatch{ClearBudgetCap: true}).Apply(cs); err != nil {
		t.Fatal(err)
	}
	if cs.BudgetCapCents != nil {
		t.Fatal("cap should be cleared")
	}
}

func TestInvalidPatchLeavesCloudSpaceUntouched(t *testing.T) {
	cases := map[string]SettingsPatch{
		"provider":      {Provider: ptr("oracle")},
		"region":        {Region: ptr("EU West 2")},
		"negative cap":  {BudgetCapCents: ptr(int64(-1))},
		"huge cap":      {BudgetCapCents: ptr(int64(maxBudgetCapCents + 1))},
		"cap and clear": {BudgetCapCents: ptr(int64(1)), ClearBudgetCap: true},
		"currency":      {BudgetCurrency: ptr("JPY")},
		"mode":          {BudgetMode: ptr("delete_everything")},
		"no pcts":       {BudgetAlertPcts: []int{}},
		"pct range":     {BudgetAlertPcts: []int{0}},
		"too many pcts": {BudgetAlertPcts: []int{10, 20, 30, 40, 50, 60}},
		"rate":          {ReportHourlyRateCents: ptr(int64(-5))},
		"minutes":       {ReportManualIncidentMinutes: ptr(-1)},
	}
	for name, patch := range cases {
		t.Run(name, func(t *testing.T) {
			cs := &CloudSpace{Region: "eu-west-2", BudgetCapCents: ptr(int64(100))}
			cs.ApplyDefaults()
			before := *cs
			// Pair the bad field with a valid one (unless the bad field is the
			// region itself) to prove a rejected patch writes nothing at all.
			if patch.Region == nil {
				patch.Region = ptr("us-east-1")
			}
			if err := patch.Apply(cs); !errors.Is(err, ErrInvalidSettings) {
				t.Fatalf("want ErrInvalidSettings, got %v", err)
			}
			if !reflect.DeepEqual(before, *cs) {
				t.Fatalf("invalid patch modified the cloudspace: %+v -> %+v", before, *cs)
			}
		})
	}
}

func TestApplyDefaultsPlacement(t *testing.T) {
	cs := &CloudSpace{}
	cs.ApplyDefaults()
	if cs.PlacementType != PlacementTKS || cs.PlacementClusterID != "" {
		t.Fatalf("placement = %q/%q, want tks with no cluster", cs.PlacementType, cs.PlacementClusterID)
	}

	cs = &CloudSpace{PlacementType: PlacementCluster, PlacementClusterID: "c-1"}
	cs.ApplyDefaults()
	if cs.PlacementType != PlacementCluster || cs.PlacementClusterID != "c-1" {
		t.Fatalf("ApplyDefaults overwrote a set placement: %q/%q", cs.PlacementType, cs.PlacementClusterID)
	}
}
