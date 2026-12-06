package argo

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// dataRun is an Argo v4-shaped data-pipeline Workflow, failed at its
// transform step after the extract step retried once.
const dataRun = `{
  "apiVersion": "argoproj.io/v1alpha1",
  "kind": "Workflow",
  "metadata": {
    "name": "dp-etl-x7k2p", "namespace": "kubeopera-data-tenant-a", "uid": "u-1", "resourceVersion": "42",
    "creationTimestamp": "2026-10-01T09:59:58Z",
    "labels": {
      "kubeopera.io/tenant-id": "tenant-SPOOFED",
      "kubeopera.io/data-pipeline-id": "p1",
      "kubeopera.io/data-pipeline-version": "3",
      "workflows.argoproj.io/controller-instanceid": "kubeopera-data"
    }
  },
  "spec": {
    "workflowTemplateRef": {"name": "dp-etl-v3"},
    "arguments": {"parameters": [{"name": "source-system", "value": "orders-db"}]}
  },
  "status": {
    "phase": "Failed", "message": "child 'dp-etl-x7k2p-3' failed", "progress": "1/2",
    "startedAt": "2026-10-01T10:00:00Z", "finishedAt": "2026-10-01T10:05:00Z",
    "nodes": {
      "dp-etl-x7k2p": {"id": "dp-etl-x7k2p", "name": "dp-etl-x7k2p", "displayName": "dp-etl-x7k2p", "type": "DAG", "phase": "Failed",
        "children": ["dp-etl-x7k2p-1"]},
      "dp-etl-x7k2p-1": {"id": "dp-etl-x7k2p-1", "name": "dp-etl-x7k2p.extract", "displayName": "extract", "type": "Retry", "phase": "Succeeded",
        "templateName": "step-extract", "boundaryID": "dp-etl-x7k2p", "children": ["dp-etl-x7k2p-2", "dp-etl-x7k2p-4"],
        "outputs": {"artifacts": [{"name": "raw-data", "s3": {"key": "tenants/tenant-a/dp-etl-x7k2p/dp-etl-x7k2p-extract-4/raw-data.tgz"}}]}},
      "dp-etl-x7k2p-2": {"id": "dp-etl-x7k2p-2", "name": "dp-etl-x7k2p.extract(0)", "displayName": "extract(0)", "type": "Pod", "phase": "Failed",
        "startedAt": "2026-10-01T10:00:01Z", "outputs": {"exitCode": "1"}},
      "dp-etl-x7k2p-3": {"id": "dp-etl-x7k2p-3", "name": "dp-etl-x7k2p.transform", "displayName": "transform", "type": "Pod", "phase": "Failed",
        "templateName": "step-transform", "message": "Error (exit code 2)",
        "outputs": {"exitCode": "2", "artifacts": [{"name": "main-logs", "s3": {"key": "tenants/tenant-a/dp-etl-x7k2p/dp-etl-x7k2p-transform-3/main.log"}}]}},
      "dp-etl-x7k2p-4": {"id": "dp-etl-x7k2p-4", "name": "dp-etl-x7k2p.extract(1)", "displayName": "extract(1)", "type": "Pod", "phase": "Succeeded",
        "startedAt": "2026-10-01T10:01:00Z", "outputs": {"exitCode": "0"}}
    }
  }
}`

func load(t *testing.T, s string) *unstructured.Unstructured {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: m}
}

var host = ports.ClusterInfo{ID: "host-1", Provider: "aws", Region: "eu-north-1", IsHost: true}

func tenants(ns string) string {
	if ns == "kubeopera-data-tenant-a" {
		return "tenant-a"
	}
	return ""
}

func TestNormalize_DataPipelineRun(t *testing.T) {
	rec := Normalize(load(t, dataRun), host, tenants)

	// Attribution comes from the namespace, never the Workflow's own label.
	if rec.TenantID == nil || *rec.TenantID != "tenant-a" {
		t.Fatalf("tenant = %v, want tenant-a from the namespace", rec.TenantID)
	}
	if rec.Source != domain.SourceDataPipeline || *rec.DataPipelineID != "p1" || *rec.DataPipelineVersion != 3 {
		t.Fatalf("source/pipeline = %s %v %v", rec.Source, rec.DataPipelineID, rec.DataPipelineVersion)
	}
	if rec.ClusterID != "host-1" || rec.Region != "eu-north-1" || rec.Provider != "aws" {
		t.Fatalf("cluster tag = %s %s %s", rec.ClusterID, rec.Region, rec.Provider)
	}
	if rec.TemplateRef != "dp-etl-v3" || rec.Phase != "Failed" || rec.Progress != "1/2" || rec.ResourceVersion != "42" {
		t.Fatalf("header = %+v", rec)
	}
	if rec.Parameters["source-system"] != "orders-db" {
		t.Fatalf("parameters = %v", rec.Parameters)
	}
	if len(rec.DAGSnapshot) != 5 {
		t.Fatalf("got %d nodes", len(rec.DAGSnapshot))
	}
	nodes := map[string]domain.DAGNode{}
	for _, n := range rec.DAGSnapshot {
		nodes[n.ID] = n
	}
	transform := nodes["dp-etl-x7k2p-3"]
	if transform.ExitCode == nil || *transform.ExitCode != 2 || transform.Artifacts[0].Name != domain.LogsArtifactName {
		t.Fatalf("transform node = %+v", transform)
	}
	extract := nodes["dp-etl-x7k2p-1"]
	if len(extract.Children) != 2 || extract.Artifacts[0].Key == "" || extract.BoundaryID != "dp-etl-x7k2p" {
		t.Fatalf("extract retry node = %+v", extract)
	}
}

func TestNormalize_CIRunOnHostKeepsItsTenant(t *testing.T) {
	u := load(t, `{"metadata":{"name":"ci-abc","namespace":"kubeopera-builds","labels":{"kubeopera.io/run-id":"r1","kubeopera.io/tenant-id":"tenant-b"}},
		"spec":{"workflowTemplateRef":{"name":"kubeopera-ci-pipeline"}},"status":{"phase":"Running"}}`)
	rec := Normalize(u, host, tenants)
	if rec.Source != domain.SourceCI || rec.TenantID == nil || *rec.TenantID != "tenant-b" {
		t.Fatalf("CI run = %s %v", rec.Source, rec.TenantID)
	}
}

func TestNormalize_OtherClustersAreNeverTenantOwned(t *testing.T) {
	other := ports.ClusterInfo{ID: "gke-1", Provider: "gcp", Region: "us-central1"}
	u := load(t, `{"metadata":{"name":"wf","namespace":"kubeopera-builds","labels":{"kubeopera.io/run-id":"r1","kubeopera.io/tenant-id":"tenant-b"}},"status":{}}`)
	rec := Normalize(u, other, tenants)
	if rec.TenantID != nil || rec.Source != domain.SourceExternal {
		t.Fatalf("labels on another cluster must not attribute a tenant: %s %v", rec.Source, rec.TenantID)
	}
	if rec.Phase != domain.PhasePending {
		t.Fatalf("empty phase = %q, want Pending", rec.Phase)
	}
}
