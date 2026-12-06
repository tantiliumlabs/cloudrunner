package argo

import (
	"sort"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

const (
	labelTenantID        = "kubeopera.io/tenant-id"
	labelRunID           = "kubeopera.io/run-id"
	labelPipelineID      = "kubeopera.io/data-pipeline-id"
	labelPipelineVersion = "kubeopera.io/data-pipeline-version"
	labelWorkflowTmpl    = "workflows.argoproj.io/workflow-template"
	labelCronWorkflow    = "workflows.argoproj.io/cron-workflow"
)

// TenantResolver maps a host namespace to the tenant owning it ("" when
// it isn't a tenant data namespace). Backed by the namespace's own label,
// which only this service sets -- Workflow labels in a data namespace are
// never trusted for attribution.
type TenantResolver func(namespace string) string

// Normalize turns a Workflow into the cluster-tagged record kept in
// workflow_runs. Same node handling as build-service's Snapshot.
func Normalize(u *unstructured.Unstructured, c ports.ClusterInfo, tenantOf TenantResolver) *domain.WorkflowRecord {
	labels := u.GetLabels()
	rec := &domain.WorkflowRecord{
		ClusterID: c.ID, Region: c.Region, Provider: c.Provider,
		Namespace: u.GetNamespace(), Name: u.GetName(), UID: string(u.GetUID()),
		Source: domain.SourceExternal, Labels: labels, ResourceVersion: u.GetResourceVersion(),
	}

	// Attribution: only on the host, and only from sources this platform
	// controls.
	if c.IsHost {
		if tenant := tenantOf(rec.Namespace); tenant != "" {
			rec.TenantID = &tenant
			if pid := labels[labelPipelineID]; pid != "" {
				rec.Source = domain.SourceDataPipeline
				rec.DataPipelineID = &pid
				if v, err := strconv.Atoi(labels[labelPipelineVersion]); err == nil {
					rec.DataPipelineVersion = &v
				}
			}
		} else if rec.Namespace == domain.CINamespace && labels[labelRunID] != "" {
			rec.Source = domain.SourceCI
			if t := labels[labelTenantID]; t != "" {
				rec.TenantID = &t
			}
		}
	}

	rec.TemplateRef, _, _ = unstructured.NestedString(u.Object, "spec", "workflowTemplateRef", "name")
	if rec.TemplateRef == "" {
		rec.TemplateRef = labels[labelWorkflowTmpl]
	}
	rec.CronWorkflow = labels[labelCronWorkflow]
	rec.Phase, _, _ = unstructured.NestedString(u.Object, "status", "phase")
	if rec.Phase == "" {
		rec.Phase = domain.PhasePending
	}
	rec.Message, _, _ = unstructured.NestedString(u.Object, "status", "message")
	rec.Progress, _, _ = unstructured.NestedString(u.Object, "status", "progress")
	rec.Shutdown, _, _ = unstructured.NestedString(u.Object, "spec", "shutdown")
	rec.StartedAt = nestedTime(u.Object, "status", "startedAt")
	rec.FinishedAt = nestedTime(u.Object, "status", "finishedAt")
	if rec.StartedAt == nil {
		t := u.GetCreationTimestamp().Time
		if !t.IsZero() {
			rec.StartedAt = &t
		}
	}
	rec.Parameters = parameters(u.Object, "spec", "arguments")
	if rd, ok, _ := unstructured.NestedMap(u.Object, "status", "resourcesDuration"); ok && len(rd) > 0 {
		rec.ResourcesDuration = map[string]int64{}
		for k, v := range rd {
			switch n := v.(type) {
			case int64:
				rec.ResourcesDuration[k] = n
			case float64:
				rec.ResourcesDuration[k] = int64(n)
			}
		}
	}

	nodes, _, _ := unstructured.NestedMap(u.Object, "status", "nodes")
	for id, raw := range nodes {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		n := domain.DAGNode{ID: id}
		n.Name, _, _ = unstructured.NestedString(m, "name")
		n.DisplayName, _, _ = unstructured.NestedString(m, "displayName")
		n.TemplateName, _, _ = unstructured.NestedString(m, "templateName")
		n.Type, _, _ = unstructured.NestedString(m, "type")
		n.Phase, _, _ = unstructured.NestedString(m, "phase")
		n.Message, _, _ = unstructured.NestedString(m, "message")
		n.BoundaryID, _, _ = unstructured.NestedString(m, "boundaryID")
		n.Progress, _, _ = unstructured.NestedString(m, "progress")
		n.Children, _, _ = unstructured.NestedStringSlice(m, "children")
		n.StartedAt = nestedTime(m, "startedAt")
		n.FinishedAt = nestedTime(m, "finishedAt")
		n.Inputs = parameters(m, "inputs")
		n.Outputs = parameters(m, "outputs")
		if code, ok, _ := unstructured.NestedString(m, "outputs", "exitCode"); ok {
			if c, err := strconv.Atoi(code); err == nil {
				n.ExitCode = &c
			}
		}
		arts, _, _ := unstructured.NestedSlice(m, "outputs", "artifacts")
		for _, a := range arts {
			am, ok := a.(map[string]interface{})
			if !ok {
				continue
			}
			ref := domain.ArtifactRef{}
			ref.Name, _ = am["name"].(string)
			ref.Key, _, _ = unstructured.NestedString(am, "s3", "key")
			if ref.Name != "" {
				n.Artifacts = append(n.Artifacts, ref)
			}
		}
		rec.DAGSnapshot = append(rec.DAGSnapshot, n)
	}
	sort.Slice(rec.DAGSnapshot, func(i, j int) bool { return rec.DAGSnapshot[i].ID < rec.DAGSnapshot[j].ID })
	return rec
}

func parameters(m map[string]interface{}, fields ...string) map[string]string {
	list, _, _ := unstructured.NestedSlice(m, append(fields, "parameters")...)
	if len(list) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, p := range list {
		pm, ok := p.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := pm["name"].(string)
		value, _ := pm["value"].(string)
		if name != "" {
			out[name] = value
		}
	}
	return out
}

func nestedTime(m map[string]interface{}, fields ...string) *time.Time {
	v, ok, _ := unstructured.NestedString(m, fields...)
	if !ok || v == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	return &t
}
