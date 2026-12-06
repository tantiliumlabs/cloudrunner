package services

import (
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// Stage kinds, matching cicd-gateway's StageKind* and the WorkflowTemplate's
// template names (kubeopera-ci-pipeline in fluxcd apps/argo-ci).
const (
	kindBuild    = "build"
	kindScan     = "scan"
	kindApproval = "approval"
	kindDeploy   = "deploy"
)

// stageState is one cicd-gateway stage as derived from the Workflow.
type stageState struct {
	Name        string
	Kind        string
	Environment string
	Position    int
	Status      string
	StartedAt   *time.Time
	FinishedAt  *time.Time
	Message     string
	ExitCode    *int
	// PodNode is the node whose pod holds this stage's logs (the latest
	// attempt, for a retried step); nil before the step has run.
	PodNode *ports.WorkflowNode
}

// runState is a whole run as derived from the Workflow.
type runState struct {
	Status string
	Reason string
	Digest string
	Stages []stageState
}

// expectedStages lists every stage a run will show, in order, before any
// of them has started -- so the UI can draw the whole pipeline (including
// approval gates far ahead) from the first report.
func expectedStages(spec *domain.RunSpec) []stageState {
	stages := []stageState{
		{Name: "build", Kind: kindBuild, Position: 0, Status: domain.RunQueued},
		{Name: "scan", Kind: kindScan, Position: 1, Status: domain.RunQueued},
	}
	envs := append([]domain.EnvironmentSpec(nil), spec.Pipeline.Environments...)
	sort.Slice(envs, func(i, j int) bool { return envs[i].Position < envs[j].Position })
	for _, env := range envs {
		if env.RequiresApproval {
			stages = append(stages, stageState{
				Name: "approve-" + env.Name, Kind: kindApproval, Environment: env.Name,
				Position: 10 + 2*env.Position, Status: domain.RunQueued,
			})
		}
		stages = append(stages, stageState{
			Name: "deploy-" + env.Name, Kind: kindDeploy, Environment: env.Name,
			Position: 11 + 2*env.Position, Status: domain.RunQueued,
		})
	}
	return stages
}

// stageKey maps a Workflow node to the stage it belongs to ("" = not a
// stage node: DAG/Steps/StepGroup plumbing, the recursive promote
// template, ...).
func stageKey(n *ports.WorkflowNode) string {
	switch n.Type {
	case "DAG", "Steps", "StepGroup", "TaskGroup":
		return ""
	}
	tmpl := n.TemplateName
	if tmpl == "" {
		tmpl = n.DisplayName
	}
	switch tmpl {
	case kindBuild:
		return "build"
	case kindScan:
		return "scan"
	case kindApproval, "approve":
		if env := n.Inputs["env"]; env != "" {
			return "approve-" + env
		}
	case kindDeploy:
		if env := n.Inputs["env"]; env != "" {
			return "deploy-" + env
		}
	}
	return ""
}

func nodeStatus(n *ports.WorkflowNode) string {
	switch n.Phase {
	case "Pending", "Running":
		if n.Type == "Suspend" {
			return domain.RunAwaitingApproval
		}
		return domain.RunRunning
	case "Succeeded":
		return domain.RunSuccess
	case "Failed", "Error":
		return domain.RunFailed
	case "Skipped", "Omitted":
		return domain.RunSkipped
	default:
		return domain.RunQueued
	}
}

func isStageTerminal(status string) bool {
	return domain.IsRunTerminal(status) || status == domain.RunSkipped
}

// mapWorkflow derives the run's status and stages from its Workflow.
func mapWorkflow(wf *ports.WorkflowSnapshot, spec *domain.RunSpec) runState {
	stages := expectedStages(spec)
	index := map[string]int{}
	for i := range stages {
		index[stages[i].Name] = i
	}

	// Group stage nodes. A retried step shows up as one Retry node (whose
	// phase is the step's overall outcome) plus one Pod node per attempt.
	type group struct {
		retry   *ports.WorkflowNode
		attempt *ports.WorkflowNode
	}
	groups := map[string]*group{}
	var digest string
	for i := range wf.Nodes {
		n := &wf.Nodes[i]
		key := stageKey(n)
		if key == "" {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &group{}
			groups[key] = g
		}
		if n.Type == "Retry" {
			g.retry = n
			continue
		}
		if g.attempt == nil || later(n.StartedAt, g.attempt.StartedAt) {
			g.attempt = n
		}
		if key == "build" && n.Outputs["digest"] != "" {
			digest = n.Outputs["digest"]
		}
	}

	awaiting := false
	var firstFailure *stageState
	for key, g := range groups {
		i, ok := index[key]
		if !ok {
			continue // a stage the frozen spec doesn't know -- ignore
		}
		st := &stages[i]
		primary := g.attempt
		if g.retry != nil {
			primary = g.retry
		}
		if primary == nil {
			continue
		}
		st.Status = nodeStatus(primary)
		st.StartedAt = primary.StartedAt
		st.FinishedAt = primary.FinishedAt
		st.Message = primary.Message
		if g.attempt != nil {
			st.PodNode = g.attempt
			st.ExitCode = g.attempt.ExitCode
			if st.Message == "" {
				st.Message = g.attempt.Message
			}
		}
		if st.Status == domain.RunAwaitingApproval {
			awaiting = true
		}
	}
	for i := range stages {
		if stages[i].Status == domain.RunFailed && (firstFailure == nil || stages[i].Position < firstFailure.Position) {
			firstFailure = &stages[i]
		}
	}

	out := runState{Digest: digest}
	switch wf.Phase {
	case "Succeeded":
		out.Status = domain.RunSuccess
	case "Failed", "Error":
		out.Status = domain.RunFailed
		if wf.Shutdown == "Terminate" {
			out.Status = domain.RunCancelled
		}
		switch {
		case firstFailure != nil && firstFailure.Message != "":
			out.Reason = firstFailure.Name + ": " + firstFailure.Message
		case wf.Message != "":
			out.Reason = wf.Message
		}
	case "Running":
		out.Status = domain.RunRunning
		if awaiting {
			out.Status = domain.RunAwaitingApproval
		}
	default:
		out.Status = domain.RunQueued
		if len(groups) > 0 {
			out.Status = domain.RunRunning
		}
	}

	// Once the run is over, nothing still pending will ever run.
	if domain.IsRunTerminal(out.Status) {
		for i := range stages {
			if isStageTerminal(stages[i].Status) {
				continue
			}
			if out.Status == domain.RunCancelled {
				stages[i].Status = domain.RunCancelled
			} else if stages[i].Status == domain.RunQueued {
				stages[i].Status = domain.RunSkipped
			} else {
				stages[i].Status = domain.RunFailed
			}
			if stages[i].FinishedAt == nil {
				stages[i].FinishedAt = wf.FinishedAt
			}
		}
	}
	out.Stages = stages
	return out
}

func later(a, b *time.Time) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.After(*b)
}
