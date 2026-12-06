package services

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

var mlLimits = Limits{MaxCPU: resource.MustParse("8"), MaxMemory: resource.MustParse("32Gi"), MaxGPU: 2}

var mlEnv = MLEnvironment{MLflowURL: "http://mlflow.kubeopera-mlflow.svc:5000", Bucket: "artifacts", Region: "eu-north-1"}

// mlSpec is the spec document's pipeline: prepare-dataset → validate-dataset
// → train (GPU, checkpointed) → evaluate (scorecard), then register → gate →
// staging + smoke test → canary → analysis → promote.
func mlSpec() domain.PipelineSpec {
	return domain.PipelineSpec{
		Parameters: []domain.Parameter{{Name: "dataset", Value: "s3://datasets/fraud/2026-10"}},
		Steps: []domain.Step{
			{Name: "prepare-dataset", Image: "trainer:1", Args: []string{"prepare", "{{workflow.parameters.dataset}}"},
				OutputArtifacts: []domain.OutputArtifact{{Name: "data", Path: "/data"}}},
			{Name: "validate-dataset", Image: "trainer:1", Dependencies: []string{"prepare-dataset"},
				InputArtifacts: []domain.InputArtifact{{Name: "data", FromStep: "prepare-dataset", FromArtifact: "data", Path: "/data"}}},
			{Name: "train", Image: "trainer:1", Dependencies: []string{"prepare-dataset", "validate-dataset"}, Checkpoint: true,
				Resources:       domain.Resources{GPU: 1, MemoryLimit: "16Gi"},
				InputArtifacts:  []domain.InputArtifact{{Name: "data", FromStep: "prepare-dataset", FromArtifact: "data", Path: "/data"}},
				OutputArtifacts: []domain.OutputArtifact{{Name: "model", Path: "/out/model"}}},
			{Name: "evaluate", Image: "trainer:1", Dependencies: []string{"train"},
				InputArtifacts:  []domain.InputArtifact{{Name: "model", FromStep: "train", FromArtifact: "model", Path: "/model"}},
				OutputArtifacts: []domain.OutputArtifact{{Name: "scorecard", Path: "/out/eval_scorecard.json"}}},
			{Name: "smoke-test", Image: "curlimages/curl:8.10.1", Command: []string{"sh", "-c", "curl -fsS $KUBEOPERA_STAGING_URL/v2/health/ready"}},
		},
		ML: &domain.MLSpec{
			Model:         domain.MLModelSpec{Name: "fraud-detector", Framework: domain.FrameworkSKLearn},
			ModelArtifact: domain.ArtifactSelector{Step: "train", Artifact: "model"},
			Scorecard:     domain.ArtifactSelector{Step: "evaluate", Artifact: "scorecard"},
			Gate: domain.GateSpec{Metrics: []domain.MetricThreshold{{Name: "accuracy", Op: ">=", Threshold: 0.8},
				{Name: "p95_latency_ms", Op: "<=", Threshold: 200}}, CompareToChampion: true, MaxRegression: 0.01},
			Deploy: domain.DeploySpec{Enabled: true, Staging: true, SmokeTestStep: "smoke-test", CanaryPercent: 10,
				AnalysisMinutes: 5, MaxErrorRate: 0.01, MaxP95Ms: 300, MinReplicas: 0, MaxReplicas: 3},
			Tracking: domain.TrackingSpec{MLflow: true},
		},
	}
}

func compileML(t *testing.T, spec domain.PipelineSpec) map[string]interface{} {
	t.Helper()
	if errs := ValidateSpec(spec, testSecrets, mlLimits); len(errs) > 0 {
		t.Fatalf("ValidateSpec: %v", errs)
	}
	if errs := ValidateMLSpec(spec, mlEnv); len(errs) > 0 {
		t.Fatalf("ValidateMLSpec: %v", errs)
	}
	obj := Compile(CompileInput{Namespace: testNS, TenantID: "tenant-a", PipelineID: "p1", PipelineName: "fraud", Version: 1, Spec: spec, ML: mlEnv})
	ForceTemplate(obj, testNS, TemplateName("fraud", 1), PipelineLabels("tenant-a", "p1", 1))
	return obj
}

func taskByName(t *testing.T, obj map[string]interface{}, name string) map[string]interface{} {
	t.Helper()
	main := templateByName(t, obj, "main")
	for _, raw := range main["dag"].(map[string]interface{})["tasks"].([]interface{}) {
		if task := raw.(map[string]interface{}); task["name"] == name {
			return task
		}
	}
	t.Fatalf("no task %q", name)
	return nil
}

func TestCompileML_SpecPipelinePassesTheValidator(t *testing.T) {
	obj := compileML(t, mlSpec())
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: mlLimits, ML: true}); len(errs) > 0 {
		t.Fatalf("compiled ML template fails the allowlist: %v", errs)
	}
	// The same template is refused as a data pipeline: GPU scheduling and
	// the ML Secrets are ML-only.
	errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: mlLimits})
	joined := strings.Join(errs, "\n")
	for _, want := range []string{"nodeSelector isn't allowed", "tolerations isn't allowed", "nvidia.com/gpu isn't allowed", "mlflow-creds"} {
		if !strings.Contains(joined, want) {
			t.Errorf("data-mode validation should report %q; got:\n%s", want, joined)
		}
	}
}

func TestCompileML_GPUStepScheduling(t *testing.T) {
	obj := compileML(t, mlSpec())
	train := templateByName(t, obj, "step-train")
	if train["nodeSelector"].(map[string]interface{})[GPUPoolLabel] != GPUPoolValue {
		t.Fatalf("nodeSelector = %v", train["nodeSelector"])
	}
	tol := train["tolerations"].([]interface{})[0].(map[string]interface{})
	if tol["key"] != GPUTaintKey || tol["effect"] != "NoSchedule" {
		t.Fatalf("toleration = %v", tol)
	}
	lim := train["container"].(map[string]interface{})["resources"].(map[string]interface{})["limits"].(map[string]interface{})
	if lim[GPUResource] != "1" {
		t.Fatalf("limits = %v", lim)
	}
	if rs := train["retryStrategy"].(map[string]interface{}); rs["limit"] != "1" {
		t.Fatalf("GPU steps default to one retry (spot reclaim); got %v", rs)
	}
	env := envNames(train["container"].(map[string]interface{}))
	for _, want := range []string{"MLFLOW_TRACKING_URI", "MLFLOW_EXPERIMENT_NAME", "KUBEOPERA_CHECKPOINT_URI", "KUBEOPERA_ML_STORAGE_URI"} {
		if !env[want] {
			t.Errorf("train lacks %s (env %v)", want, env)
		}
	}
	// CPU steps stay off the GPU pool and get no storage credentials.
	prep := templateByName(t, obj, "step-prepare-dataset")
	if prep["nodeSelector"] != nil || prep["tolerations"] != nil {
		t.Fatalf("CPU step was scheduled on the GPU pool: %v", prep)
	}
	if envNames(prep["container"].(map[string]interface{}))["KUBEOPERA_CHECKPOINT_URI"] {
		t.Fatal("a step without checkpointing got storage credentials")
	}
	// The model and scorecard are stored unarchived for the registry.
	outs := train["outputs"].(map[string]interface{})["artifacts"].([]interface{})
	if outs[0].(map[string]interface{})["archive"] == nil {
		t.Fatal("model artifact is archived")
	}
}

func envNames(c map[string]interface{}) map[string]bool {
	out := map[string]bool{}
	list, _ := c["env"].([]interface{})
	for _, raw := range list {
		out[raw.(map[string]interface{})["name"].(string)] = true
	}
	return out
}

func TestCompileML_ControlStagesAndGating(t *testing.T) {
	obj := compileML(t, mlSpec())
	reg := taskByName(t, obj, domain.StageRegister)
	if deps := reg["dependencies"].([]interface{}); len(deps) != 1 || deps[0] != "evaluate" {
		t.Fatalf("register should wait for the compute leaves (evaluate), got %v", deps)
	}
	if reg["when"] != nil {
		t.Fatal("registration must not be gated")
	}
	for _, name := range []string{domain.StageDeployStaging, "smoke-test", domain.StageDeployCanary, domain.StageAnalyze, domain.StagePromote} {
		if task := taskByName(t, obj, name); task["when"] != gatePassed {
			t.Errorf("%s isn't gated on the promotion gate: when=%v", name, task["when"])
		}
	}
	if deps := taskByName(t, obj, "smoke-test")["dependencies"].([]interface{}); deps[0] != domain.StageDeployStaging {
		t.Fatalf("smoke test should run after the staging deploy, deps=%v", deps)
	}
	if deps := taskByName(t, obj, domain.StageDeployCanary)["dependencies"].([]interface{}); deps[0] != "smoke-test" {
		t.Fatalf("canary should follow the smoke test, deps=%v", deps)
	}
	gate := templateByName(t, obj, domain.MLStageTemplate(domain.StageGate))
	if gate["suspend"] == nil || gate["outputs"] == nil {
		t.Fatalf("gate template = %v", gate)
	}
	if obj["spec"].(map[string]interface{})["onExit"] != domain.MLStageTemplate(domain.StageFinalize) {
		t.Fatal("finalize exit handler missing")
	}
	if !envNames(templateByName(t, obj, "step-smoke-test")["container"].(map[string]interface{}))["KUBEOPERA_STAGING_URL"] {
		t.Fatal("smoke test doesn't get the staging URL")
	}
}

func TestCompileML_PyTorchJob(t *testing.T) {
	spec := mlSpec()
	spec.Steps = append(spec.Steps[:2], domain.Step{Name: "train-dist", Kind: domain.StepPyTorchJob, Dependencies: []string{"validate-dataset"},
		PyTorchJob: &domain.PyTorchJobStep{Image: "trainer:1", Command: []string{"torchrun", "train.py"}, Workers: 2, GPUsPerWorker: 1,
			Resources: domain.Resources{MemoryLimit: "16Gi"}}},
		domain.Step{Name: "export", Image: "trainer:1", Dependencies: []string{"train-dist"},
			OutputArtifacts: []domain.OutputArtifact{{Name: "model", Path: "/out/model"}, {Name: "scorecard", Path: "/out/eval.json"}}})
	spec.ML.ModelArtifact = domain.ArtifactSelector{Step: "export", Artifact: "model"}
	spec.ML.Scorecard = domain.ArtifactSelector{Step: "export", Artifact: "scorecard"}
	spec.ML.Deploy = domain.DeploySpec{Enabled: false}
	obj := compileML(t, spec)
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: mlLimits, ML: true}); len(errs) > 0 {
		t.Fatalf("PyTorchJob template fails the allowlist: %v", errs)
	}
	res := templateByName(t, obj, "step-train-dist")["resource"].(map[string]interface{})
	var job map[string]interface{}
	if err := yaml.Unmarshal([]byte(res["manifest"].(string)), &job); err != nil {
		t.Fatal(err)
	}
	replicas := job["spec"].(map[string]interface{})["pytorchReplicaSpecs"].(map[string]interface{})
	worker := replicas["Worker"].(map[string]interface{})
	pod := worker["template"].(map[string]interface{})["spec"].(map[string]interface{})
	if worker["replicas"].(float64) != 2 || pod["serviceAccountName"] != MLTrainerServiceAccount || pod["automountServiceAccountToken"] != false {
		t.Fatalf("worker replica = %v", worker)
	}
	if pod["nodeSelector"] == nil {
		t.Fatal("GPU workers not scheduled on the GPU pool")
	}
	// No deployment: only register, gate and finalize.
	for _, raw := range templateByName(t, obj, "main")["dag"].(map[string]interface{})["tasks"].([]interface{}) {
		if n := raw.(map[string]interface{})["name"]; n == domain.StageDeployCanary {
			t.Fatal("deploy stages compiled with deployment off")
		}
	}

	// A tenant can't widen the job's identity or scheduling.
	tampered := strings.Replace(res["manifest"].(string), MLTrainerServiceAccount, "default", 1)
	tampered = strings.Replace(tampered, "kubeopera.io/node-pool: gpu", "kubernetes.io/hostname: control-plane", 1)
	res["manifest"] = tampered
	errs := strings.Join(ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: mlLimits, ML: true}), "\n")
	if !strings.Contains(errs, "serviceAccountName must be ml-trainer") || !strings.Contains(errs, "nodeSelector isn't allowed") {
		t.Fatalf("tampered PyTorchJob accepted: %s", errs)
	}
}

func TestValidateMLSpec_Problems(t *testing.T) {
	cases := map[string]func(*domain.PipelineSpec){
		"model name must be":              func(s *domain.PipelineSpec) { s.ML.Model.Name = "Fraud Detector" },
		"framework must be":               func(s *domain.PipelineSpec) { s.ML.Model.Framework = "tensorflow-1" },
		"has no output artifact":          func(s *domain.PipelineSpec) { s.ML.Scorecard.Artifact = "nope" },
		"comparison must be":              func(s *domain.PipelineSpec) { s.ML.Gate.Metrics[0].Op = ">" },
		"canary traffic":                  func(s *domain.PipelineSpec) { s.ML.Deploy.CanaryPercent = 90 },
		"reserved for a Tantilium stage":  func(s *domain.PipelineSpec) { s.Steps[1].Name = domain.StageGate },
		"can't depend on the smoke test":  func(s *domain.PipelineSpec) { s.Steps[3].Dependencies = append(s.Steps[3].Dependencies, "smoke-test") },
		"needs deployment with a staging": func(s *domain.PipelineSpec) { s.ML.Deploy.Staging = false },
		"replicas":                        func(s *domain.PipelineSpec) { s.ML.Deploy.MinReplicas = 5 },
	}
	for want, mutate := range cases {
		spec := mlSpec()
		mutate(&spec)
		errs := strings.Join(append(ValidateSpec(spec, testSecrets, mlLimits), ValidateMLSpec(spec, mlEnv)...), "\n")
		if !strings.Contains(errs, want) {
			t.Errorf("%q: not reported; got:\n%s", want, errs)
		}
	}
	// GPU and PyTorchJob are refused in data pipelines.
	data := mlSpec()
	data.ML = nil
	errs := strings.Join(ValidateSpec(data, testSecrets, mlLimits), "\n")
	if !strings.Contains(errs, "GPUs and checkpoints are for ML pipelines") {
		t.Fatalf("GPU accepted in a data pipeline: %s", errs)
	}
	// More GPUs than a step may have.
	spec := mlSpec()
	spec.Steps[2].Resources.GPU = 4
	if errs := strings.Join(ValidateSpec(spec, testSecrets, mlLimits), "\n"); !strings.Contains(errs, "at most 2 GPUs") {
		t.Fatalf("GPU cap not enforced: %s", errs)
	}
}
