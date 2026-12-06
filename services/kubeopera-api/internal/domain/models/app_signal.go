package models

import (
	"fmt"
	"sort"
	"time"
)

// SignalKind is what is wrong with a running app, as seen from its pods.
type SignalKind string

const (
	SignalImagePullFailed SignalKind = "image_pull_failed"
	SignalOOMKilled       SignalKind = "oom_killed"
	SignalCrashLoop       SignalKind = "crash_loop"
	SignalUnavailable     SignalKind = "unavailable"
	// SignalJobFailed is a run of a job that failed (background services).
	SignalJobFailed SignalKind = "job_failed"
	// SignalSLOBurn is an SLO using its error budget too fast.
	SignalSLOBurn SignalKind = "slo_burn"
	// SignalRecovered follows one of the above once the app is healthy again.
	SignalRecovered SignalKind = "recovered"
)

// oomRecency bounds how old an out-of-memory kill may be and still count:
// a container keeps its last termination reason until it next exits.
const oomRecency = 15 * time.Minute

// AppSignal is one change in an app's health, published as app.signal.
type AppSignal struct {
	ID           string
	Kind         SignalKind
	Severity     string // high | critical, empty for recovered
	TenantID     string
	CloudSpaceID string
	AppID        string
	AppName      string
	// HostNamespace is the vCluster's namespace on the host cluster, the
	// dimension tenant incident lists are already scoped by.
	HostNamespace string
	Summary       string
	Evidence      []SignalEvidence
	DetectedAt    time.Time
}

// SignalEvidence backs a signal's summary with something checkable.
type SignalEvidence struct {
	Kind  string `json:"kind"`  // instance | image | replicas
	Label string `json:"label"` // shown to the tenant
	Ref   string `json:"ref"`   // e.g. pod/<namespace>/<name>
}

// PodState is the part of a pod the diagnosis looks at.
type PodState struct {
	Namespace  string
	Name       string
	Ready      bool
	Containers []ContainerState
}

type ContainerState struct {
	Name           string
	Image          string
	RestartCount   int
	WaitingReason  string // e.g. CrashLoopBackOff, ImagePullBackOff
	WaitingMessage string
	// LastTermination* describe the previous run of the container.
	LastTerminationReason string // e.g. OOMKilled, Error
	LastExitCode          int
	LastTerminatedAt      time.Time
	MemoryLimit           string
}

// Diagnosis is the worst problem found in one look at an app, if any.
type Diagnosis struct {
	Kind     SignalKind // empty when healthy
	Severity string
	Summary  string
	Evidence []SignalEvidence
}

// DiagnosePods checks an app's pods, worst problem first: an image that
// can't be pulled, then an out-of-memory kill, then a crash loop, then no
// ready copies at all. desired is the Deployment's replica count.
func DiagnosePods(appName string, desired int, pods []PodState, now time.Time) Diagnosis {
	if desired == 0 {
		return Diagnosis{}
	}
	pods = append([]PodState(nil), pods...)
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })

	ready := 0
	for _, p := range pods {
		if p.Ready {
			ready++
		}
	}
	severity := "high"
	if ready == 0 {
		severity = "critical"
	}
	replicas := SignalEvidence{
		Kind:  "replicas",
		Label: fmt.Sprintf("%d of %d copies ready", ready, desired),
		Ref:   "deployment/" + appName,
	}

	var pull, oom, crash []SignalEvidence
	var pullImage, memLimit string
	restarts, lastExit := 0, 0
	for _, p := range pods {
		ref := "pod/" + p.Namespace + "/" + p.Name
		for _, c := range p.Containers {
			switch {
			case c.WaitingReason == "ImagePullBackOff" || c.WaitingReason == "ErrImagePull" || c.WaitingReason == "InvalidImageName":
				pull = append(pull, SignalEvidence{Kind: "image", Label: fmt.Sprintf("%s: %s couldn't be pulled", p.Name, c.Image), Ref: ref})
				if pullImage == "" {
					pullImage = c.Image
				}
			case c.LastTerminationReason == "OOMKilled" && !c.LastTerminatedAt.IsZero() && now.Sub(c.LastTerminatedAt) <= oomRecency:
				label := fmt.Sprintf("%s ran out of memory at %s", p.Name, c.LastTerminatedAt.UTC().Format("15:04 UTC"))
				if c.MemoryLimit != "" {
					label += " (limit " + c.MemoryLimit + ")"
					memLimit = c.MemoryLimit
				}
				oom = append(oom, SignalEvidence{Kind: "instance", Label: label, Ref: ref})
			case c.WaitingReason == "CrashLoopBackOff":
				crash = append(crash, SignalEvidence{Kind: "instance", Label: fmt.Sprintf("%s restarted %d times, last exit code %d", p.Name, c.RestartCount, c.LastExitCode), Ref: ref})
				if c.RestartCount > restarts {
					restarts, lastExit = c.RestartCount, c.LastExitCode
				}
			}
		}
	}

	switch {
	case len(pull) > 0:
		return Diagnosis{Kind: SignalImagePullFailed, Severity: "critical",
			Summary:  fmt.Sprintf("%s can't start: its image %s couldn't be downloaded.", appName, pullImage),
			Evidence: append(pull, replicas)}
	case len(oom) > 0:
		summary := fmt.Sprintf("%s ran out of memory and was restarted.", appName)
		if memLimit != "" {
			summary = fmt.Sprintf("%s ran out of memory (limit %s) and was restarted.", appName, memLimit)
		}
		return Diagnosis{Kind: SignalOOMKilled, Severity: severity, Summary: summary, Evidence: append(oom, replicas)}
	case len(crash) > 0:
		return Diagnosis{Kind: SignalCrashLoop, Severity: severity,
			Summary:  fmt.Sprintf("%s keeps crashing: it restarted %d times, last exit code %d.", appName, restarts, lastExit),
			Evidence: append(crash, replicas)}
	case ready == 0:
		return Diagnosis{Kind: SignalUnavailable, Severity: "critical",
			Summary:  fmt.Sprintf("%s has no running copies: 0 of %d ready.", appName, desired),
			Evidence: []SignalEvidence{replicas}}
	}
	return Diagnosis{}
}
