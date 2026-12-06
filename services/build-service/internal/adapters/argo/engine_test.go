package argo

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A trimmed Workflow as Argo v4 stores it, paused at an approval gate.
const pausedWorkflow = `{
  "apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
  "metadata": {"name": "ci-x7k2p", "namespace": "kubeopera-builds", "labels": {"kubeopera.io/run-id": "run-1"}},
  "spec": {"workflowTemplateRef": {"name": "kubeopera-ci-pipeline"}},
  "status": {
    "phase": "Running", "startedAt": "2026-10-01T12:00:00Z",
    "nodes": {
      "ci-x7k2p": {"id": "ci-x7k2p", "name": "ci-x7k2p", "displayName": "ci-x7k2p", "type": "DAG", "templateName": "main", "phase": "Running"},
      "ci-x7k2p-1": {"id": "ci-x7k2p-1", "name": "ci-x7k2p.build", "displayName": "build", "type": "Pod", "templateName": "build",
        "phase": "Succeeded", "startedAt": "2026-10-01T12:00:01Z", "finishedAt": "2026-10-01T12:03:00Z",
        "outputs": {"parameters": [{"name": "digest", "value": "sha256:abc"}], "exitCode": "0"}},
      "ci-x7k2p-2": {"id": "ci-x7k2p-2", "name": "ci-x7k2p.promote[0].approve", "displayName": "approve", "type": "Suspend", "templateName": "approval",
        "phase": "Running", "startedAt": "2026-10-01T12:05:00Z",
        "inputs": {"parameters": [{"name": "env", "value": "staging"}]}}
    }
  }
}`

func TestSnapshot(t *testing.T) {
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(pausedWorkflow), &obj); err != nil {
		t.Fatal(err)
	}
	s := Snapshot(&unstructured.Unstructured{Object: obj})

	if s.Name != "ci-x7k2p" || s.RunID != "run-1" || s.Phase != "Running" || s.StartedAt == nil {
		t.Fatalf("snapshot header = %+v", s)
	}
	if len(s.Nodes) != 3 {
		t.Fatalf("nodes = %d", len(s.Nodes))
	}
	byID := map[string]int{}
	for i, n := range s.Nodes {
		byID[n.ID] = i
	}
	build := s.Nodes[byID["ci-x7k2p-1"]]
	if build.Outputs["digest"] != "sha256:abc" || build.ExitCode == nil || *build.ExitCode != 0 || build.FinishedAt == nil {
		t.Fatalf("build node = %+v", build)
	}
	gate := s.Nodes[byID["ci-x7k2p-2"]]
	if gate.Type != "Suspend" || gate.TemplateName != "approval" || gate.Inputs["env"] != "staging" {
		t.Fatalf("approval node = %+v", gate)
	}
}

func TestLastLines(t *testing.T) {
	if got := lastLines("a\nb\nc\nd", 2); got != "c\nd" {
		t.Fatalf("lastLines = %q", got)
	}
}
