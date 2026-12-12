package main

import (
	"strings"
	"testing"
	"time"
)

func TestAnomaliesUseThePlatformsSeverities(t *testing.T) {
	got := anomalies(&HealthAnalysis{HealthScore: 40, Issues: []HealthIssue{
		{Severity: "critical", Component: "postgres", Description: "down"},
		{Severity: "Warning", Component: "redis"},
		{Severity: "info", Component: "docs"},
		{Severity: "", Component: "odd"},
	}}, "kubeopera-core")
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2: %+v", len(got), got)
	}
	if got[0].Severity != "critical" || got[1].Severity != "medium" {
		t.Errorf("severities = %q, %q", got[0].Severity, got[1].Severity)
	}
	if got[0].Namespace != "kubeopera-core" || got[0].Resource != "postgres" || got[0].Message != "down" {
		t.Errorf("message = %+v", got[0])
	}
}

func TestIssueDedupe(t *testing.T) {
	d := issueDedupe{every: time.Hour}
	m := AnomalyMessage{Severity: "critical", Resource: "Postgres"}
	now := time.Now()
	if !d.allow(m, now) {
		t.Fatal("first report refused")
	}
	if !d.allow(m, now) {
		t.Fatal("an unpublished report must be retried")
	}
	d.mark(m, now)
	if d.allow(AnomalyMessage{Severity: "critical", Resource: "postgres "}, now.Add(59*time.Minute)) {
		t.Error("repeat within the hour allowed")
	}
	if !d.allow(AnomalyMessage{Severity: "medium", Resource: "postgres"}, now) {
		t.Error("a different severity refused")
	}
	if !d.allow(m, now.Add(time.Hour)) {
		t.Error("report after an hour refused")
	}
}

func TestClipKeepsTheEnd(t *testing.T) {
	if got := clip("abcdef", 3); !strings.HasSuffix(got, "def") || strings.Contains(got, "c") {
		t.Errorf("clip = %q", got)
	}
}
