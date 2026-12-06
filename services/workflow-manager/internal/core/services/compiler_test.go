package services

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

var testLimits = Limits{MaxCPU: resource.MustParse("4"), MaxMemory: resource.MustParse("8Gi")}

// etlSpec is the spec document's pipeline: extract → validate → transform
// → quality-check → load, artifacts handed along the chain.
func etlSpec() domain.PipelineSpec {
	return domain.PipelineSpec{
		Parameters: []domain.Parameter{{Name: "source-system", Value: "orders-db"}},
		Steps: []domain.Step{
			{Name: "extract", Image: "registry.internal/pipelines/extractor:1.4.0", Command: []string{"python", "extract.py"},
				Args:            []string{"--source={{workflow.parameters.source-system}}", "--output=/data/raw"},
				SecretRefs:      []string{"source-db"},
				OutputArtifacts: []domain.OutputArtifact{{Name: "raw-data", Path: "/data/raw"}},
				Retry:           &domain.RetryPolicy{Limit: 3, Policy: "OnFailure", Backoff: &domain.Backoff{Duration: "30s", Factor: 2, MaxDuration: "5m"}},
				Resources:       domain.Resources{CPURequest: "500m", MemoryRequest: "512Mi", CPULimit: "1", MemoryLimit: "1Gi"}},
			{Name: "validate-schema", Image: "validator:1.2.0", Dependencies: []string{"extract"},
				InputArtifacts:  []domain.InputArtifact{{Name: "input-data", FromStep: "extract", FromArtifact: "raw-data", Path: "/data/raw"}},
				OutputArtifacts: []domain.OutputArtifact{{Name: "validated-data", Path: "/data/validated"}}},
			{Name: "transform", Image: "spark-runner:3.5.0", Dependencies: []string{"validate-schema"},
				InputArtifacts:  []domain.InputArtifact{{Name: "input-data", FromStep: "validate-schema", FromArtifact: "validated-data", Path: "/data/validated"}},
				OutputArtifacts: []domain.OutputArtifact{{Name: "transformed-data", Path: "/data/transformed"}},
				TimeoutSeconds:  3600},
			{Name: "quality-check", Image: "quality-gate:1.0.0", Dependencies: []string{"transform"},
				InputArtifacts:  []domain.InputArtifact{{Name: "transformed-data", FromStep: "transform", FromArtifact: "transformed-data", Path: "/data/transformed"}},
				OutputArtifacts: []domain.OutputArtifact{{Name: "passed-data", Path: "/data/passed"}}},
			{Name: "load-warehouse", Image: "loader:1.1.0", Dependencies: []string{"quality-check"}, SecretRefs: []string{"warehouse"},
				InputArtifacts: []domain.InputArtifact{{Name: "final-data", FromStep: "quality-check", FromArtifact: "passed-data", Path: "/data/final"}},
				Retry:          &domain.RetryPolicy{Limit: 5, Policy: "Always"}},
		},
	}
}

var testSecrets = map[string]bool{"source-db": true, "warehouse": true}

const testNS = "kubeopera-data-tenant-a"

func compileETL(t *testing.T, spec domain.PipelineSpec) map[string]interface{} {
	t.Helper()
	if errs := ValidateSpec(spec, testSecrets, testLimits); len(errs) > 0 {
		t.Fatalf("ValidateSpec: %v", errs)
	}
	obj := Compile(CompileInput{Namespace: testNS, TenantID: "tenant-a", PipelineID: "p1", PipelineName: "etl", Version: 3, Spec: spec})
	ForceTemplate(obj, testNS, TemplateName("etl", 3), PipelineLabels("tenant-a", "p1", 3))
	return obj
}

func templateByName(t *testing.T, obj map[string]interface{}, name string) map[string]interface{} {
	t.Helper()
	for _, raw := range obj["spec"].(map[string]interface{})["templates"].([]interface{}) {
		if tm := raw.(map[string]interface{}); tm["name"] == name {
			return tm
		}
	}
	t.Fatalf("no template %q", name)
	return nil
}

func TestCompile_ETL_PassesValidatorAndIsDeepCopyable(t *testing.T) {
	obj := compileETL(t, etlSpec())
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: testLimits}); len(errs) > 0 {
		t.Fatalf("compiled template fails the allowlist: %v", errs)
	}
	// The dynamic client deep-copies objects; a non-JSON type (int,
	// []string) would panic there rather than here.
	_ = runtime.DeepCopyJSON(obj)

	md := obj["metadata"].(map[string]interface{})
	if md["name"] != "dp-etl-v3" || md["namespace"] != testNS {
		t.Fatalf("metadata = %v", md)
	}
	spec := obj["spec"].(map[string]interface{})
	if spec["serviceAccountName"] != ExecutorServiceAccount || spec["automountServiceAccountToken"] != false {
		t.Fatalf("executor identity not forced: %v", spec)
	}
	wfLabels := spec["workflowMetadata"].(map[string]interface{})["labels"].(map[string]interface{})
	if wfLabels[LabelInstanceID] != ControllerInstanceID || wfLabels[LabelPipelineID] != "p1" || wfLabels[LabelPipelineVersion] != "3" {
		t.Fatalf("workflow labels = %v", wfLabels)
	}

	tasks := templateByName(t, obj, "main")["dag"].(map[string]interface{})["tasks"].([]interface{})
	if len(tasks) != 5 {
		t.Fatalf("got %d tasks", len(tasks))
	}
	validate := tasks[1].(map[string]interface{})
	if deps := validate["dependencies"].([]interface{}); len(deps) != 1 || deps[0] != "extract" {
		t.Fatalf("validate-schema dependencies = %v", deps)
	}
	from := validate["arguments"].(map[string]interface{})["artifacts"].([]interface{})[0].(map[string]interface{})["from"]
	if from != "{{tasks.extract.outputs.artifacts.raw-data}}" {
		t.Fatalf("artifact from = %v", from)
	}

	extract := templateByName(t, obj, "step-extract")
	rs := extract["retryStrategy"].(map[string]interface{})
	if rs["limit"] != "3" || rs["retryPolicy"] != "OnFailure" || rs["backoff"].(map[string]interface{})["maxDuration"] != "5m" {
		t.Fatalf("retryStrategy = %v", rs)
	}
	c := extract["container"].(map[string]interface{})
	envFrom := c["envFrom"].([]interface{})[0].(map[string]interface{})["secretRef"].(map[string]interface{})["name"]
	if envFrom != "ds-source-db" {
		t.Fatalf("envFrom = %v", envFrom)
	}
	if args := c["args"].([]interface{}); args[0] != "--source={{workflow.parameters.source-system}}" {
		t.Fatalf("args = %v", args)
	}
	if templateByName(t, obj, "step-transform")["activeDeadlineSeconds"] != int64(3600) {
		t.Fatal("step timeout not compiled")
	}
}

func TestCompile_FanOut_UsesInputParameter(t *testing.T) {
	spec := domain.PipelineSpec{Steps: []domain.Step{
		{Name: "list-partitions", Image: "lister:1"},
		{Name: "extract-per-partition", Image: "extractor:1", Dependencies: []string{"list-partitions"},
			Args:   []string{"--partition={{item}}"},
			FanOut: &domain.FanOut{FromStep: "list-partitions"}},
	}}
	obj := compileETL(t, spec)
	task := templateByName(t, obj, "main")["dag"].(map[string]interface{})["tasks"].([]interface{})[1].(map[string]interface{})
	if task["withParam"] != "{{tasks.list-partitions.outputs.result}}" {
		t.Fatalf("withParam = %v", task["withParam"])
	}
	args := templateByName(t, obj, "step-extract-per-partition")["container"].(map[string]interface{})["args"].([]interface{})
	if args[0] != "--partition={{inputs.parameters.item}}" {
		t.Fatalf("{{item}} not rewritten: %v", args)
	}
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: testLimits}); len(errs) > 0 {
		t.Fatalf("fan-out template fails the allowlist: %v", errs)
	}
}

func TestValidateSpec_Problems(t *testing.T) {
	base := func() domain.PipelineSpec { return etlSpec() }
	cases := []struct {
		name   string
		mutate func(*domain.PipelineSpec)
		want   string
	}{
		{"cycle", func(s *domain.PipelineSpec) { s.Steps[0].Dependencies = []string{"load-warehouse"} }, "cycle"},
		{"unknown dependency", func(s *domain.PipelineSpec) { s.Steps[1].Dependencies = []string{"nope"} }, "unknown step"},
		{"undeclared parameter", func(s *domain.PipelineSpec) { s.Steps[0].Args = []string{"{{workflow.parameters.region}}"} }, "undeclared parameter"},
		{"unsupported placeholder", func(s *domain.PipelineSpec) { s.Steps[0].Args = []string{"{{=sprig.env('X')}}"} }, "isn't supported"},
		{"item without fan-out", func(s *domain.PipelineSpec) { s.Steps[0].Args = []string{"{{item}}"} }, "doesn't fan out"},
		{"artifact from non-dependency", func(s *domain.PipelineSpec) { s.Steps[2].InputArtifacts[0].FromStep = "extract" }, "must be one of its dependencies"},
		{"missing upstream artifact", func(s *domain.PipelineSpec) { s.Steps[1].InputArtifacts[0].FromArtifact = "nope" }, "has no output artifact"},
		{"unknown secret", func(s *domain.PipelineSpec) { s.Steps[0].SecretRefs = []string{"other"} }, "unknown secret"},
		{"over cpu max", func(s *domain.PipelineSpec) { s.Steps[0].Resources.CPULimit = "16" }, "exceeds the per-step maximum"},
		{"relative path", func(s *domain.PipelineSpec) { s.Steps[0].OutputArtifacts[0].Path = "data/raw" }, "absolute path"},
		{"bad retry policy", func(s *domain.PipelineSpec) { s.Steps[0].Retry.Policy = "Sometimes" }, "retry policy"},
		{"duplicate step", func(s *domain.PipelineSpec) { s.Steps[1].Name = "extract" }, "declared twice"},
		{"no image", func(s *domain.PipelineSpec) { s.Steps[0].Image = " " }, "image is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base()
			tc.mutate(&s)
			errs := ValidateSpec(s, testSecrets, testLimits)
			if !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, errs)
			}
		})
	}
}

func TestCompileCron_PointsAtTemplateWithScheduleLabels(t *testing.T) {
	p := &domain.DataPipeline{ID: "p1", TenantID: "tenant-a", Name: "etl", Namespace: testNS, CurrentVersion: 2,
		Schedule: "0 2 * * *", Timezone: "Europe/London", SchedulePaused: true}
	cron := CompileCron(p, TemplateName("etl", 2))
	_ = runtime.DeepCopyJSON(cron)
	spec := cron["spec"].(map[string]interface{})
	if spec["schedules"].([]interface{})[0] != "0 2 * * *" || spec["suspend"] != true || spec["concurrencyPolicy"] != "Forbid" {
		t.Fatalf("cron spec = %v", spec)
	}
	ref := spec["workflowSpec"].(map[string]interface{})["workflowTemplateRef"].(map[string]interface{})["name"]
	if ref != "dp-etl-v2" {
		t.Fatalf("template ref = %v", ref)
	}
	labels := spec["workflowMetadata"].(map[string]interface{})["labels"].(map[string]interface{})
	if labels[LabelTriggeredBy] != "schedule" || labels[LabelInstanceID] != ControllerInstanceID {
		t.Fatalf("cron workflow labels = %v", labels)
	}
}

func TestBuildRunWorkflow_OnlyReferencesTemplate(t *testing.T) {
	p := &domain.DataPipeline{ID: "p1", TenantID: "tenant-a", Name: "etl", Namespace: testNS}
	wf := BuildRunWorkflow(p, 4, "dp-etl-v4", "manual", map[string]string{"source-system": "billing"})
	_ = runtime.DeepCopyJSON(wf)
	spec := wf["spec"].(map[string]interface{})
	if len(spec) != 2 || spec["workflowTemplateRef"] == nil || spec["arguments"] == nil {
		t.Fatalf("a run must only carry the template ref and arguments (templateReferencing: Strict): %v", spec)
	}
}
