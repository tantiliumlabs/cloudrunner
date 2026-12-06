package models

import (
	"strings"
	"testing"
	"time"
)

var diagNow = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

func pod(name string, ready bool, cs ...ContainerState) PodState {
	return PodState{Namespace: "default", Name: name, Ready: ready, Containers: cs}
}

func TestDiagnoseHealthyApp(t *testing.T) {
	d := DiagnosePods("api", 2, []PodState{pod("api-1", true, ContainerState{Name: "api"}), pod("api-2", true, ContainerState{Name: "api"})}, diagNow)
	if d.Kind != "" {
		t.Fatalf("healthy app diagnosed as %q", d.Kind)
	}
}

func TestDiagnoseScaledToZeroIsNotAProblem(t *testing.T) {
	if d := DiagnosePods("api", 0, nil, diagNow); d.Kind != "" {
		t.Fatalf("got %q", d.Kind)
	}
}

func TestDiagnoseCrashLoop(t *testing.T) {
	d := DiagnosePods("api", 2, []PodState{
		pod("api-1", true, ContainerState{Name: "api"}),
		pod("api-2", false, ContainerState{Name: "api", WaitingReason: "CrashLoopBackOff", RestartCount: 5, LastExitCode: 1, LastTerminationReason: "Error"}),
	}, diagNow)
	if d.Kind != SignalCrashLoop || d.Severity != "high" {
		t.Fatalf("got %q/%q", d.Kind, d.Severity)
	}
	if !strings.Contains(d.Summary, "restarted 5 times, last exit code 1") {
		t.Fatalf("summary: %s", d.Summary)
	}
	if len(d.Evidence) != 2 || d.Evidence[0].Ref != "pod/default/api-2" || d.Evidence[1].Label != "1 of 2 copies ready" {
		t.Fatalf("evidence: %+v", d.Evidence)
	}
}

func TestDiagnoseRecentOOMOutranksCrashLoop(t *testing.T) {
	d := DiagnosePods("api", 1, []PodState{
		pod("api-1", false, ContainerState{Name: "api", WaitingReason: "CrashLoopBackOff", RestartCount: 3,
			LastTerminationReason: "OOMKilled", LastExitCode: 137, LastTerminatedAt: diagNow.Add(-2 * time.Minute), MemoryLimit: "512Mi"}),
	}, diagNow)
	if d.Kind != SignalOOMKilled || d.Severity != "critical" {
		t.Fatalf("got %q/%q", d.Kind, d.Severity)
	}
	if d.Summary != "api ran out of memory (limit 512Mi) and was restarted." {
		t.Fatalf("summary: %s", d.Summary)
	}
}

func TestDiagnoseOldOOMIsIgnored(t *testing.T) {
	d := DiagnosePods("api", 1, []PodState{
		pod("api-1", true, ContainerState{Name: "api", LastTerminationReason: "OOMKilled", LastTerminatedAt: diagNow.Add(-2 * time.Hour)}),
	}, diagNow)
	if d.Kind != "" {
		t.Fatalf("an out-of-memory kill two hours ago on a ready app is not a current problem, got %q", d.Kind)
	}
}

func TestDiagnoseImagePullOutranksEverything(t *testing.T) {
	d := DiagnosePods("api", 2, []PodState{
		pod("api-1", false, ContainerState{Name: "api", WaitingReason: "CrashLoopBackOff", RestartCount: 9}),
		pod("api-2", false, ContainerState{Name: "api", Image: "registry/api:v2", WaitingReason: "ImagePullBackOff"}),
	}, diagNow)
	if d.Kind != SignalImagePullFailed || d.Severity != "critical" || !strings.Contains(d.Summary, "registry/api:v2") {
		t.Fatalf("got %+v", d)
	}
}

func TestDiagnoseNoReadyCopies(t *testing.T) {
	d := DiagnosePods("api", 2, []PodState{pod("api-1", false, ContainerState{Name: "api"})}, diagNow)
	if d.Kind != SignalUnavailable || d.Severity != "critical" || d.Summary != "api has no running copies: 0 of 2 ready." {
		t.Fatalf("got %+v", d)
	}
	if d2 := DiagnosePods("api", 1, nil, diagNow); d2.Kind != SignalUnavailable {
		t.Fatalf("no pods at all is unavailable, got %q", d2.Kind)
	}
}
