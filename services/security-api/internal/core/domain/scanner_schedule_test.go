package domain

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// 2026-11-23 is a Monday.
func TestDecide_Schedule(t *testing.T) {
	c := ScannerControl{Schedule: DefaultScannerSchedule()} // weekdays 10:00 UTC for 3h
	cases := []struct {
		now    string
		run    bool
		reason string
		until  string
	}{
		{"2026-11-23T09:59:00Z", false, ScannerReasonOutside, "2026-11-23T10:00:00Z"},
		{"2026-11-23T10:00:00Z", true, ScannerReasonSchedule, "2026-11-23T13:00:00Z"},
		{"2026-11-23T12:59:59Z", true, ScannerReasonSchedule, "2026-11-23T13:00:00Z"},
		{"2026-11-23T13:00:00Z", false, ScannerReasonOutside, "2026-11-24T10:00:00Z"},
		// Friday afternoon: next start is Monday.
		{"2026-11-27T14:00:00Z", false, ScannerReasonOutside, "2026-11-30T10:00:00Z"},
		{"2026-11-28T10:30:00Z", false, ScannerReasonOutside, "2026-11-30T10:00:00Z"},
	}
	for _, tc := range cases {
		d := c.Decide(at(tc.now))
		if d.Run != tc.run || d.Reason != tc.reason || !d.Until.Equal(at(tc.until)) {
			t.Errorf("%s: got run=%v reason=%s until=%s", tc.now, d.Run, d.Reason, d.Until.UTC().Format(time.RFC3339))
		}
	}
}

func TestDecide_WindowPastMidnightAndTimezone(t *testing.T) {
	s := ScannerSchedule{Enabled: true, Days: []time.Weekday{time.Monday}, StartTime: "23:00", DurationMinutes: 120, Timezone: "Europe/London"}
	c := ScannerControl{Schedule: s}
	// Monday 23:30 London (GMT in November) through Tuesday 01:00.
	if d := c.Decide(at("2026-11-24T00:30:00Z")); !d.Run || !d.Until.Equal(at("2026-11-24T01:00:00Z")) {
		t.Fatalf("window started Monday should still be open on Tuesday: %+v", d)
	}
	// In summer London is UTC+1, so 23:00 local is 22:00 UTC.
	if d := c.Decide(at("2026-06-01T22:15:00Z")); !d.Run {
		t.Fatalf("summer window should follow BST: %+v", d)
	}
}

func TestStartAndStop(t *testing.T) {
	c := ScannerControl{Schedule: DefaultScannerSchedule()}

	// Manual start on a Saturday runs for the asked time, then stops.
	sat := at("2026-11-28T09:00:00Z")
	c2, err := c.Start(sat, 2*time.Hour, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if d := c2.Decide(sat.Add(time.Hour)); !d.Run || d.Reason != ScannerReasonManualStart {
		t.Fatalf("manual start: %+v", d)
	}
	if d := c2.Decide(sat.Add(2 * time.Hour)); d.Run {
		t.Fatalf("manual start should end after 2h: %+v", d)
	}

	// Stopping outside the window ends the manual start.
	if c3 := c2.Stop(sat.Add(time.Minute), "admin@example.com"); c3.Override != nil || c3.Decide(sat.Add(time.Minute)).Run {
		t.Fatalf("stop outside window should clear the override: %+v", c3.Override)
	}

	// Stopping inside the window holds until the window ends, then the
	// schedule resumes as normal the next day.
	mon := at("2026-11-23T11:00:00Z")
	c4 := c.Stop(mon, "admin@example.com")
	if d := c4.Decide(mon); d.Run || d.Reason != ScannerReasonManualStop || !d.Until.Equal(at("2026-11-23T13:00:00Z")) {
		t.Fatalf("stop inside window: %+v", d)
	}
	if d := c4.Decide(at("2026-11-24T10:30:00Z")); !d.Run {
		t.Fatalf("schedule should resume the next day: %+v", d)
	}

	if _, err := c.Start(sat, 5*time.Minute, ""); err == nil {
		t.Fatalf("a 5-minute run should be rejected")
	}
}

func TestDecide_ScheduleOff(t *testing.T) {
	s := DefaultScannerSchedule()
	s.Enabled = false
	c := ScannerControl{Schedule: s}
	if d := c.Decide(at("2026-11-23T11:00:00Z")); d.Run || d.Reason != ScannerReasonScheduleOff || !d.NextStart.IsZero() {
		t.Fatalf("schedule off: %+v", d)
	}
}

func TestValidate(t *testing.T) {
	good := DefaultScannerSchedule()
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*ScannerSchedule){
		func(s *ScannerSchedule) { s.StartTime = "24:00" },
		func(s *ScannerSchedule) { s.StartTime = "9:00" },
		func(s *ScannerSchedule) { s.DurationMinutes = 10 },
		func(s *ScannerSchedule) { s.DurationMinutes = 1441 },
		func(s *ScannerSchedule) { s.Timezone = "Mars/Olympus" },
		func(s *ScannerSchedule) { s.Timezone = "" },
		func(s *ScannerSchedule) { s.Days = []time.Weekday{1, 1} },
		func(s *ScannerSchedule) { s.Days = []time.Weekday{7} },
		func(s *ScannerSchedule) { s.Days = nil },
	}
	for i, mutate := range bad {
		s := DefaultScannerSchedule()
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("case %d should be rejected: %+v", i, s)
		}
	}
	off := DefaultScannerSchedule()
	off.Enabled, off.Days = false, nil
	if err := off.Validate(); err != nil {
		t.Errorf("a switched-off schedule needs no days: %v", err)
	}
}
