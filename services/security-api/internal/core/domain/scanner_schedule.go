package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// The cluster scanners (Trivy, Falco, Kyverno's background scans) are
// heavy enough that on a cost-sensitive cluster they run only part of the
// day. ScannerControl is when they run: a daily window on chosen weekdays,
// plus a manual start or stop that overrides the window for a while.

// ScannerSchedule is the recurring window. Days are the weekdays the window
// starts on (it may run past midnight).
type ScannerSchedule struct {
	Enabled bool           `json:"enabled"`
	Days    []time.Weekday `json:"days" swaggertype:"array,integer"`
	// StartTime is "HH:MM" in Timezone.
	StartTime       string `json:"start_time"`
	DurationMinutes int    `json:"duration_minutes"`
	// Timezone is an IANA name such as "UTC" or "Europe/London".
	Timezone string `json:"timezone"`
}

const (
	MinScannerMinutes = 15
	MaxScannerMinutes = 24 * 60
)

// DefaultScannerSchedule is three hours from 10:00 UTC on weekdays, inside
// dev's working-hours uptime (07:00–19:00 UTC, Monday to Friday).
func DefaultScannerSchedule() ScannerSchedule {
	return ScannerSchedule{
		Enabled:         true,
		Days:            []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		StartTime:       "10:00",
		DurationMinutes: 180,
		Timezone:        "UTC",
	}
}

var startTimeRegexp = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate rejects a schedule that can't be followed.
func (s ScannerSchedule) Validate() error {
	if !startTimeRegexp.MatchString(s.StartTime) {
		return fmt.Errorf("start_time must be HH:MM (24-hour), got %q", s.StartTime)
	}
	if s.DurationMinutes < MinScannerMinutes || s.DurationMinutes > MaxScannerMinutes {
		return fmt.Errorf("duration_minutes must be between %d and %d", MinScannerMinutes, MaxScannerMinutes)
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" {
		return fmt.Errorf("unknown timezone %q", s.Timezone)
	}
	seen := map[time.Weekday]bool{}
	for _, d := range s.Days {
		if d < time.Sunday || d > time.Saturday {
			return fmt.Errorf("days must be 0 (Sunday) to 6 (Saturday), got %d", d)
		}
		if seen[d] {
			return fmt.Errorf("day %d is listed twice", d)
		}
		seen[d] = true
	}
	if s.Enabled && len(s.Days) == 0 {
		return errors.New("pick at least one day, or turn the schedule off")
	}
	return nil
}

func (s ScannerSchedule) location() *time.Location {
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// windowStarting is the window that starts on the calendar day of day (in
// the schedule's timezone), whether or not that weekday is scheduled.
func (s ScannerSchedule) windowStarting(day time.Time) (time.Time, time.Time) {
	var h, m int
	_, _ = fmt.Sscanf(s.StartTime, "%d:%d", &h, &m)
	start := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, day.Location())
	return start, start.Add(time.Duration(s.DurationMinutes) * time.Minute)
}

// WindowAt returns the scheduled window that contains now.
func (s ScannerSchedule) WindowAt(now time.Time) (start, end time.Time, ok bool) {
	if !s.Enabled {
		return time.Time{}, time.Time{}, false
	}
	local := now.In(s.location())
	// A window can run past midnight, so yesterday's may still be open.
	for _, offset := range []int{0, -1} {
		day := local.AddDate(0, 0, offset)
		if !slices.Contains(s.Days, day.Weekday()) {
			continue
		}
		start, end := s.windowStarting(day)
		if !now.Before(start) && now.Before(end) {
			return start, end, true
		}
	}
	return time.Time{}, time.Time{}, false
}

// NextStart returns the start of the next window after now.
func (s ScannerSchedule) NextStart(now time.Time) (time.Time, bool) {
	if !s.Enabled || len(s.Days) == 0 {
		return time.Time{}, false
	}
	local := now.In(s.location())
	for offset := 0; offset <= 7; offset++ {
		day := local.AddDate(0, 0, offset)
		if !slices.Contains(s.Days, day.Weekday()) {
			continue
		}
		if start, _ := s.windowStarting(day); start.After(now) {
			return start, true
		}
	}
	return time.Time{}, false
}

// Manual override modes.
const (
	ScannerOverrideRun  = "run"
	ScannerOverrideStop = "stop"
)

// ScannerOverride is a manual start or stop that holds until Until.
type ScannerOverride struct {
	Mode  string    `json:"mode"`
	Until time.Time `json:"until"`
	By    string    `json:"by,omitempty"`
}

// ScannerControl is the stored state: the schedule and any manual override.
type ScannerControl struct {
	Schedule  ScannerSchedule  `json:"schedule"`
	Override  *ScannerOverride `json:"override,omitempty"`
	UpdatedAt time.Time        `json:"updated_at"`
	UpdatedBy string           `json:"updated_by,omitempty"`
}

// Why the scanners are running or stopped.
const (
	ScannerReasonManualStart = "manual_start"
	ScannerReasonManualStop  = "manual_stop"
	ScannerReasonSchedule    = "schedule"
	ScannerReasonOutside     = "outside_schedule"
	ScannerReasonScheduleOff = "schedule_off"
)

// ScannerDecision is whether the scanners should run now, why, and when that
// next changes (zero when nothing will change it).
type ScannerDecision struct {
	Run       bool      `json:"run"`
	Reason    string    `json:"reason"`
	Until     time.Time `json:"until,omitzero"`
	NextStart time.Time `json:"next_start,omitzero"`
}

// activeOverride is the override still in force at now.
func (c ScannerControl) activeOverride(now time.Time) *ScannerOverride {
	if c.Override == nil || !now.Before(c.Override.Until) {
		return nil
	}
	return c.Override
}

// Decide says whether the scanners should run at now.
func (c ScannerControl) Decide(now time.Time) ScannerDecision {
	next, _ := c.Schedule.NextStart(now)
	if o := c.activeOverride(now); o != nil {
		if o.Mode == ScannerOverrideRun {
			return ScannerDecision{Run: true, Reason: ScannerReasonManualStart, Until: o.Until, NextStart: next}
		}
		return ScannerDecision{Run: false, Reason: ScannerReasonManualStop, Until: o.Until, NextStart: next}
	}
	if !c.Schedule.Enabled {
		return ScannerDecision{Run: false, Reason: ScannerReasonScheduleOff}
	}
	if _, end, ok := c.Schedule.WindowAt(now); ok {
		return ScannerDecision{Run: true, Reason: ScannerReasonSchedule, Until: end, NextStart: next}
	}
	return ScannerDecision{Run: false, Reason: ScannerReasonOutside, Until: next, NextStart: next}
}

// Start runs the scanners from now for d, whatever the schedule says.
func (c ScannerControl) Start(now time.Time, d time.Duration, by string) (ScannerControl, error) {
	if d < MinScannerMinutes*time.Minute || d > MaxScannerMinutes*time.Minute {
		return c, fmt.Errorf("duration must be between %d and %d minutes", MinScannerMinutes, MaxScannerMinutes)
	}
	c.Override = &ScannerOverride{Mode: ScannerOverrideRun, Until: now.Add(d), By: by}
	return c, nil
}

// Stop stops the scanners now. Inside a scheduled window they stay stopped
// until the window ends (otherwise the schedule would restart them at
// once); outside one, it just ends a manual start.
func (c ScannerControl) Stop(now time.Time, by string) ScannerControl {
	if _, end, ok := c.Schedule.WindowAt(now); ok {
		c.Override = &ScannerOverride{Mode: ScannerOverrideStop, Until: end, By: by}
		return c
	}
	c.Override = nil
	return c
}

// ScannerState is one scanner workload as the cluster reports it.
type ScannerState struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	// Desired is the replicas (or, for a DaemonSet, nodes) it should run on;
	// Ready is how many are up.
	Desired int    `json:"desired"`
	Ready   int    `json:"ready"`
	Paused  bool   `json:"paused"`
	Error   string `json:"error,omitempty"`
}
