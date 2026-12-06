package cloudspace

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
)

// Allowed values for CloudSpace settings. Only AWS can host workloads today;
// the others are accepted so the UI can show them as "coming soon" without a
// schema change later, but kubeopera-api decides what is actually available.
var (
	Providers   = []string{"aws", "gcp", "azure"}
	Currencies  = []string{"GBP", "USD", "EUR"}
	BudgetModes = []string{"alert", "pause_previews"}
)

const (
	DefaultProvider = "aws"
	DefaultCurrency = "GBP"
	DefaultMode     = "alert"

	// Upper bounds keep obvious typos (an extra few zeros) out of the data.
	maxBudgetCapCents     = 100_000_000_00 // 100m in major units
	maxHourlyRateCents    = 10_000_00
	maxManualMinutes      = 7 * 24 * 60
	maxBudgetAlertEntries = 5
)

// DefaultAlertPcts is the alert schedule a new cloudspace starts with.
func DefaultAlertPcts() []int { return []int{80, 100} }

// Region codes look like the cloud's own: eu-west-2, us-east-1,
// europe-west2, westeurope. Kept loose on purpose -- kubeopera-api owns the
// list of regions that can actually host a cloudspace.
var regionPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)

var ErrInvalidSettings = errors.New("invalid cloudspace settings")

// ApplyDefaults fills settings an older client (or a row inserted before
// migration 031) left empty, so inserts never hit the NOT NULL columns with
// zero values.
func (cs *CloudSpace) ApplyDefaults() {
	if cs.Provider == "" {
		cs.Provider = DefaultProvider
	}
	if cs.BudgetCurrency == "" {
		cs.BudgetCurrency = DefaultCurrency
	}
	if cs.BudgetMode == "" {
		cs.BudgetMode = DefaultMode
	}
	if len(cs.BudgetAlertPcts) == 0 {
		cs.BudgetAlertPcts = DefaultAlertPcts()
	}
	// Migration 032: no placement means TKS.
	if cs.PlacementType == "" {
		cs.PlacementType = PlacementTKS
	}
}

// SettingsPatch is the optional settings part of a create or update
// request. A nil field leaves the current value alone; the Clear* flags
// remove an optional value (a JSON null can't be told apart from "absent"
// with plain pointers).
type SettingsPatch struct {
	Provider                    *string `json:"provider,omitempty"`
	Region                      *string `json:"region,omitempty"`
	BudgetCapCents              *int64  `json:"budget_cap_cents,omitempty"`
	ClearBudgetCap              bool    `json:"clear_budget_cap,omitempty"`
	BudgetCurrency              *string `json:"budget_currency,omitempty"`
	BudgetMode                  *string `json:"budget_mode,omitempty"`
	BudgetAlertPcts             []int   `json:"budget_alert_pcts,omitempty"`
	ReportHourlyRateCents       *int64  `json:"report_hourly_rate_cents,omitempty"`
	ReportManualIncidentMinutes *int    `json:"report_manual_incident_minutes,omitempty"`
	ReportManualDeployMinutes   *int    `json:"report_manual_deploy_minutes,omitempty"`
}

// IsEmpty reports whether the patch changes nothing.
func (p SettingsPatch) IsEmpty() bool {
	return p.Provider == nil && p.Region == nil && p.BudgetCapCents == nil && !p.ClearBudgetCap &&
		p.BudgetCurrency == nil && p.BudgetMode == nil && p.BudgetAlertPcts == nil &&
		p.ReportHourlyRateCents == nil && p.ReportManualIncidentMinutes == nil && p.ReportManualDeployMinutes == nil
}

// Apply validates the patch and, only if every field is valid, writes it
// to cs. On error cs is left unchanged.
func (p SettingsPatch) Apply(cs *CloudSpace) error {
	next := *cs
	next.BudgetAlertPcts = append([]int(nil), cs.BudgetAlertPcts...)

	if p.Provider != nil {
		if !contains(Providers, *p.Provider) {
			return fmt.Errorf("%w: provider must be one of %v", ErrInvalidSettings, Providers)
		}
		next.Provider = *p.Provider
	}
	if p.Region != nil {
		if *p.Region != "" && !regionPattern.MatchString(*p.Region) {
			return fmt.Errorf("%w: region %q is not a valid region code", ErrInvalidSettings, *p.Region)
		}
		next.Region = *p.Region
	}
	if p.ClearBudgetCap && p.BudgetCapCents != nil {
		return fmt.Errorf("%w: send either budget_cap_cents or clear_budget_cap, not both", ErrInvalidSettings)
	}
	if p.ClearBudgetCap {
		next.BudgetCapCents = nil
	}
	if p.BudgetCapCents != nil {
		if *p.BudgetCapCents < 0 || *p.BudgetCapCents > maxBudgetCapCents {
			return fmt.Errorf("%w: budget_cap_cents must be between 0 and %d", ErrInvalidSettings, int64(maxBudgetCapCents))
		}
		v := *p.BudgetCapCents
		next.BudgetCapCents = &v
	}
	if p.BudgetCurrency != nil {
		if !contains(Currencies, *p.BudgetCurrency) {
			return fmt.Errorf("%w: budget_currency must be one of %v", ErrInvalidSettings, Currencies)
		}
		next.BudgetCurrency = *p.BudgetCurrency
	}
	if p.BudgetMode != nil {
		if !contains(BudgetModes, *p.BudgetMode) {
			return fmt.Errorf("%w: budget_mode must be one of %v", ErrInvalidSettings, BudgetModes)
		}
		next.BudgetMode = *p.BudgetMode
	}
	if p.BudgetAlertPcts != nil {
		pcts, err := normaliseAlertPcts(p.BudgetAlertPcts)
		if err != nil {
			return err
		}
		next.BudgetAlertPcts = pcts
	}
	if p.ReportHourlyRateCents != nil {
		if *p.ReportHourlyRateCents < 0 || *p.ReportHourlyRateCents > maxHourlyRateCents {
			return fmt.Errorf("%w: report_hourly_rate_cents must be between 0 and %d", ErrInvalidSettings, maxHourlyRateCents)
		}
		v := *p.ReportHourlyRateCents
		next.ReportHourlyRateCents = &v
	}
	if p.ReportManualIncidentMinutes != nil {
		if err := checkMinutes("report_manual_incident_minutes", *p.ReportManualIncidentMinutes); err != nil {
			return err
		}
		v := *p.ReportManualIncidentMinutes
		next.ReportManualIncidentMinutes = &v
	}
	if p.ReportManualDeployMinutes != nil {
		if err := checkMinutes("report_manual_deploy_minutes", *p.ReportManualDeployMinutes); err != nil {
			return err
		}
		v := *p.ReportManualDeployMinutes
		next.ReportManualDeployMinutes = &v
	}

	*cs = next
	return nil
}

func normaliseAlertPcts(in []int) ([]int, error) {
	if len(in) == 0 || len(in) > maxBudgetAlertEntries {
		return nil, fmt.Errorf("%w: budget_alert_pcts needs 1 to %d values", ErrInvalidSettings, maxBudgetAlertEntries)
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(in))
	for _, p := range in {
		if p < 1 || p > 200 {
			return nil, fmt.Errorf("%w: budget_alert_pcts values must be between 1 and 200", ErrInvalidSettings)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out, nil
}

func checkMinutes(field string, v int) error {
	if v < 0 || v > maxManualMinutes {
		return fmt.Errorf("%w: %s must be between 0 and %d", ErrInvalidSettings, field, maxManualMinutes)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
