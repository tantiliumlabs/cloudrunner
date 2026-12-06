package services

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// ML pipelines compile to the same WorkflowTemplate shape as data
// pipelines, plus:
//
//   - GPU steps: an nvidia.com/gpu limit, the GPU pool's taint toleration
//     and node selector (the only scheduling fields a template may carry);
//   - PyTorchJob steps: a resource template creating a kubeflow.org/v1
//     PyTorchJob, waited on like a Spark step;
//   - tracking/checkpoint environment on every compute step;
//   - the control stages (register, gate, deploy, canary, promote) as
//     suspend nodes that workflow-manager's ML stage controller completes,
//     with deployment gated on the gate's output.

// GPUResource is the extended resource NVIDIA's device plugin exposes.
const GPUResource = "nvidia.com/gpu"

// The GPU node pool's label and taint (terraform: the compute module's GPU
// pool registers its nodes with both).
const (
	GPUPoolLabel = "kubeopera.io/node-pool"
	GPUPoolValue = "gpu"
	GPUTaintKey  = "nvidia.com/gpu"
	GPUTaintVal  = "present"
)

// Namespace identities and Secrets ML steps use.
const (
	// MLTrainerServiceAccount runs PyTorchJob replicas (no token).
	MLTrainerServiceAccount = "ml-trainer"
	// MLflowSecretName holds the tenant's MLflow credentials
	// (MLFLOW_TRACKING_USERNAME / MLFLOW_TRACKING_PASSWORD).
	MLflowSecretName = "mlflow-creds"
	// MLStorageSecretName holds the tenant's storage credentials for its
	// ML scratch prefix (AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY /
	// AWS_DEFAULT_REGION).
	MLStorageSecretName = "ml-storage"
)

// StagingEndpointSecret holds a model's staging endpoint token in the
// tenant's data namespace, for its smoke test (KUBEOPERA_STAGING_TOKEN).
func StagingEndpointSecret(model string) string { return "ml-endpoint-" + model + "-staging" }

// LabelMLStage marks a control-stage template.
const LabelMLStage = "kubeopera.io/ml-stage"

// MLEnvironment is the installation's ML setup, given to compiled steps.
type MLEnvironment struct {
	MLflowURL string // empty: tracking disabled on this installation
	Bucket    string
	Region    string
}

// GPUToleration and GPUNodeSelector are the exact scheduling values a GPU
// step gets (and the only ones the validator lets through).
func GPUToleration() map[string]interface{} {
	return map[string]interface{}{"key": GPUTaintKey, "operator": "Equal", "value": GPUTaintVal, "effect": "NoSchedule"}
}

func GPUNodeSelector() map[string]interface{} {
	return map[string]interface{}{GPUPoolLabel: GPUPoolValue}
}

var (
	// Model names become InferenceService names (DNS-1035: a letter first).
	modelNameRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	metricRe    = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,64}$`)
	frameworks  = map[string]bool{domain.FrameworkSKLearn: true, domain.FrameworkXGBoost: true, domain.FrameworkPyTorch: true,
		domain.FrameworkONNX: true, domain.FrameworkTriton: true, domain.FrameworkHuggingFace: true}
	reservedStepNames = map[string]bool{}
)

func init() {
	for _, st := range []string{domain.StageRegister, domain.StageGate, domain.StageDeployStaging, domain.StageApprove,
		domain.StageDeployCanary, domain.StageAnalyze, domain.StagePromote, domain.StageFinalize} {
		reservedStepNames[st] = true
	}
}

// ValidateMLSpec checks what an ML pipeline adds to the form model. It
// runs after ValidateSpec (so steps and artifacts are known to be sound).
func ValidateMLSpec(spec domain.PipelineSpec, env MLEnvironment) []string {
	var errs []string
	add := func(format string, a ...interface{}) { errs = append(errs, fmt.Sprintf(format, a...)) }
	ml := spec.ML
	if ml == nil {
		return []string{"an ML pipeline needs its model, gate and deployment settings"}
	}
	steps := map[string]*domain.Step{}
	for i := range spec.Steps {
		s := &spec.Steps[i]
		steps[s.Name] = s
		if reservedStepNames[s.Name] {
			add("step %q: the name is reserved for a Tantilium stage", s.Name)
		}
		if s.Kind == domain.StepSpark {
			add("step %q: Spark steps belong in data pipelines -- prepare data there and read it here", s.Name)
		}
	}

	if !modelNameRe.MatchString(ml.Model.Name) {
		add("model name must be 1-40 lowercase letters, digits or '-', starting with a letter")
	}
	if !frameworks[ml.Model.Framework] {
		add("framework must be sklearn, xgboost, pytorch, onnx, triton or huggingface")
	}
	if len(ml.Model.Task) > 100 {
		add("task is limited to 100 characters")
	}

	checkSel := func(label string, sel domain.ArtifactSelector) {
		s := steps[sel.Step]
		switch {
		case s == nil:
			add("%s: unknown step %q", label, sel.Step)
		case s.FanOut != nil:
			add("%s: step %q fans out -- pick (or add) a step that selects the best trial", label, sel.Step)
		case !hasOutput(s, sel.Artifact):
			add("%s: step %q has no output artifact %q", label, sel.Step, sel.Artifact)
		}
	}
	checkSel("model artifact", ml.ModelArtifact)
	checkSel("scorecard", ml.Scorecard)

	g := ml.Gate
	if len(g.Metrics) > 20 {
		add("at most 20 gate metrics")
	}
	seen := map[string]bool{}
	for _, m := range g.Metrics {
		if !metricRe.MatchString(m.Name) {
			add("gate metric %q: names are letters, digits, '_', '.' or '-'", m.Name)
		}
		if seen[m.Name] {
			add("gate metric %q is listed twice", m.Name)
		}
		seen[m.Name] = true
		if m.Op != ">=" && m.Op != "<=" {
			add("gate metric %q: the comparison must be >= or <=", m.Name)
		}
		if math.IsNaN(m.Threshold) || math.IsInf(m.Threshold, 0) {
			add("gate metric %q: invalid threshold", m.Name)
		}
	}
	if g.CompareToChampion && len(g.Metrics) == 0 {
		add("comparing with the production model needs at least one gate metric")
	}
	if g.MaxRegression < 0 || g.MaxRegression > 1 {
		add("the allowed regression is a fraction of the production value, between 0 and 1")
	}

	d := ml.Deploy
	if d.SmokeTestStep != "" {
		s := steps[d.SmokeTestStep]
		switch {
		case !d.Enabled || !d.Staging:
			add("a smoke test needs deployment with a staging environment")
		case s == nil:
			add("smoke test: unknown step %q", d.SmokeTestStep)
		case s.Kind == domain.StepPyTorchJob || s.FanOut != nil || len(s.InputArtifacts) > 0:
			add("smoke test step %q must be a plain container step without input artifacts", d.SmokeTestStep)
		case d.SmokeTestStep == ml.ModelArtifact.Step || d.SmokeTestStep == ml.Scorecard.Step:
			add("the smoke test step can't also produce the model or the scorecard")
		}
		for _, other := range spec.Steps {
			if contains(other.Dependencies, d.SmokeTestStep) {
				add("step %q can't depend on the smoke test step (it runs after deployment)", other.Name)
			}
		}
	}
	if d.Enabled {
		if d.CanaryPercent < 0 || d.CanaryPercent > 50 {
			add("canary traffic must be between 1 and 50 percent (0 = default 10)")
		}
		if d.AnalysisMinutes < 0 || d.AnalysisMinutes > 120 {
			add("canary analysis must be at most 120 minutes")
		}
		if d.MaxErrorRate < 0 || d.MaxErrorRate > 1 {
			add("the error-rate limit is a fraction between 0 and 1")
		}
		if d.MaxP95Ms < 0 {
			add("the latency limit can't be negative")
		}
		if d.MinReplicas < 0 || d.MaxReplicas < 0 || d.MaxReplicas > 20 || (d.MaxReplicas > 0 && d.MinReplicas > d.MaxReplicas) {
			add("replicas: 0 <= min <= max <= 20")
		}
		if d.Resources.GPU < 0 || d.Resources.GPU > 8 {
			add("a model server can use at most 8 GPUs")
		}
		if d.RuntimeVersion != "" && !regexp.MustCompile(`^[A-Za-z0-9._\-]{1,64}$`).MatchString(d.RuntimeVersion) {
			add("runtime version must be an image tag")
		}
	}
	if ml.Tracking.MLflow && env.MLflowURL == "" {
		add("experiment tracking (MLflow) isn't enabled on this installation")
	}
	return errs
}

func validatePyTorchStep(where string, s *domain.Step, limits Limits) []string {
	var errs []string
	add := func(format string, a ...interface{}) { errs = append(errs, fmt.Sprintf(where+": "+format, a...)) }
	pj := s.PyTorchJob
	if pj == nil {
		return []string{where + ": a PyTorchJob step needs its job settings"}
	}
	if img := strings.TrimSpace(pj.Image); img == "" || len(img) > 255 || strings.ContainsAny(img, " \t\n") {
		add("a training image is required")
	}
	if pj.Workers < 0 || pj.Workers > 16 {
		add("at most 16 workers")
	}
	if len(pj.Command) > 50 || len(pj.Args) > 50 || len(pj.Env) > 50 {
		add("too many command, argument or environment entries")
	}
	for _, e := range pj.Env {
		if !envNameRe.MatchString(e.Name) {
			add("invalid environment variable name %q", e.Name)
		}
	}
	if pj.GPUsPerWorker < 0 || pj.GPUsPerWorker > limits.MaxGPU {
		add("at most %d GPUs per replica", limits.MaxGPU)
	}
	if pj.Resources.GPU != 0 {
		add("set GPUs per replica, not in the resources")
	}
	errs = append(errs, validateResources(where, pj.Resources, limits)...)
	if len(s.InputArtifacts) > 0 || len(s.OutputArtifacts) > 0 || s.FanOut != nil {
		add("distributed training reads and writes S3 directly (KUBEOPERA_ML_STORAGE_URI), not step artifacts -- add a step after it that exports the model")
	}
	if s.Image != "" || len(s.Command) > 0 || len(s.Args) > 0 || len(s.Env) > 0 || s.Resources != (domain.Resources{}) {
		add("image, command, environment and resources go in the PyTorchJob settings")
	}
	return errs
}

// mlCompile carries one ML pipeline's compile context.
type mlCompile struct {
	env       MLEnvironment
	spec      *domain.MLSpec
	namespace string
	pipeline  string
}

func (m *mlCompile) experiment() string {
	return domain.TenantKey(m.namespace) + "/" + m.pipeline
}

// registered reports whether a step output is the model or scorecard.
func (m *mlCompile) registered(step, artifact string) bool {
	sel := domain.ArtifactSelector{Step: step, Artifact: artifact}
	return sel == m.spec.ModelArtifact || sel == m.spec.Scorecard
}

// stepEnv is the environment every ML compute step gets.
func (m *mlCompile) stepEnv(s domain.Step) (env []interface{}, envFrom []interface{}) {
	if m.spec.Tracking.MLflow && m.env.MLflowURL != "" {
		env = append(env,
			map[string]interface{}{"name": "MLFLOW_TRACKING_URI", "value": m.env.MLflowURL},
			map[string]interface{}{"name": "MLFLOW_EXPERIMENT_NAME", "value": m.experiment()},
			map[string]interface{}{"name": "MLFLOW_RUN_TAGS", "value": "kubeopera.workflow={{workflow.name}},kubeopera.step=" + s.Name},
		)
		envFrom = append(envFrom, map[string]interface{}{"secretRef": map[string]interface{}{"name": MLflowSecretName}})
	}
	scratch := fmt.Sprintf("s3://%s/%s", m.env.Bucket, domain.MLScratchPrefix(m.namespace))
	if s.Checkpoint || s.Kind == domain.StepPyTorchJob {
		env = append(env,
			map[string]interface{}{"name": "KUBEOPERA_ML_STORAGE_URI", "value": scratch},
			map[string]interface{}{"name": "KUBEOPERA_CHECKPOINT_URI", "value": scratch + "checkpoints/" + m.pipeline + "/{{workflow.name}}/" + s.Name + "/"},
		)
		envFrom = append(envFrom, map[string]interface{}{"secretRef": map[string]interface{}{"name": MLStorageSecretName}})
	}
	if m.spec.Deploy.SmokeTestStep == s.Name {
		// The staging endpoint and (from its Secret) its bearer token
		// (KUBEOPERA_STAGING_TOKEN).
		env = append(env, map[string]interface{}{"name": "KUBEOPERA_STAGING_URL",
			"value": fmt.Sprintf("{{tasks.%s.outputs.parameters.url}}", domain.StageDeployStaging)})
		envFrom = append(envFrom, map[string]interface{}{"secretRef": map[string]interface{}{"name": StagingEndpointSecret(m.spec.Model.Name)}})
	}
	return env, envFrom
}

func (m *mlCompile) addStepEnv(container map[string]interface{}, s domain.Step) {
	env, envFrom := m.stepEnv(s)
	if len(env) > 0 {
		cur, _ := container["env"].([]interface{})
		container["env"] = append(cur, env...)
	}
	if len(envFrom) > 0 {
		cur, _ := container["envFrom"].([]interface{})
		container["envFrom"] = append(cur, envFrom...)
	}
}

// addScheduling puts a GPU step on the GPU pool.
func (m *mlCompile) addScheduling(t map[string]interface{}, gpus int) {
	if gpus <= 0 {
		return
	}
	t["tolerations"] = []interface{}{GPUToleration()}
	t["nodeSelector"] = GPUNodeSelector()
}

// defaultRetry: GPU steps run on spot nodes, so a reclaimed node shouldn't
// fail the run -- but retries are conservative (GPU time is expensive).
func (m *mlCompile) defaultRetry(s *domain.Step) {
	gpu := s.Resources.GPU > 0 || (s.PyTorchJob != nil && s.PyTorchJob.GPUsPerWorker > 0)
	if gpu && s.Retry == nil {
		s.Retry = &domain.RetryPolicy{Limit: 1, Policy: "OnError", Backoff: &domain.Backoff{Duration: "1m"}}
	}
}

// adjustTask moves the smoke-test step after the staging deployment.
func (m *mlCompile) adjustTask(task map[string]interface{}, s domain.Step) {
	if m.spec.Deploy.SmokeTestStep != s.Name || !m.spec.Deploy.Enabled || !m.spec.Deploy.Staging {
		return
	}
	task["dependencies"] = []interface{}{domain.StageDeployStaging}
	task["when"] = gatePassed
}

// gatePassed is the condition every deployment stage runs under: a version
// that fails the gate is registered (and kept) but never deployed.
var gatePassed = fmt.Sprintf("{{tasks.%s.outputs.parameters.gate}} == passed", domain.StageGate)

// stageOutputs are the output parameters each control stage reports.
var stageOutputs = map[string][]string{
	domain.StageRegister:      {"version", "uri"},
	domain.StageGate:          {"gate", "reason"},
	domain.StageDeployStaging: {"url"},
	domain.StageDeployCanary:  {"mode"},
	domain.StageAnalyze:       {"verdict"},
}

// controlStages appends the KubeOpera stages after the compute steps.
func (m *mlCompile) controlStages(steps []domain.Step) ([]interface{}, []interface{}) {
	smoke := m.spec.Deploy.SmokeTestStep
	// register waits for every compute step that nothing else waits for
	// (the DAG's leaves), so the version is registered after the whole
	// training/evaluation part finished.
	dependedOn := map[string]bool{}
	for _, s := range steps {
		for _, d := range s.Dependencies {
			dependedOn[d] = true
		}
	}
	var leaves []string
	for _, s := range steps {
		if s.Name != smoke && !dependedOn[s.Name] {
			leaves = append(leaves, s.Name)
		}
	}
	sort.Strings(leaves)

	var tasks, templates []interface{}
	stage := func(name string, deps []string, gated bool) {
		task := map[string]interface{}{"name": name, "template": domain.MLStageTemplate(name)}
		if len(deps) > 0 {
			task["dependencies"] = strs(deps)
		}
		if gated {
			task["when"] = gatePassed
		}
		tasks = append(tasks, task)
	}
	stage(domain.StageRegister, leaves, false)
	stage(domain.StageGate, []string{domain.StageRegister}, false)
	if d := m.spec.Deploy; d.Enabled {
		last := domain.StageGate
		if d.Staging {
			stage(domain.StageDeployStaging, []string{last}, true)
			last = domain.StageDeployStaging
			if smoke != "" {
				last = smoke
			}
		}
		if d.RequireApproval {
			stage(domain.StageApprove, []string{last}, true)
			last = domain.StageApprove
		}
		stage(domain.StageDeployCanary, []string{last}, true)
		stage(domain.StageAnalyze, []string{domain.StageDeployCanary}, true)
		stage(domain.StagePromote, []string{domain.StageAnalyze}, true)
	}
	for _, st := range domain.MLStages(m.spec) {
		templates = append(templates, stageTemplate(st))
	}
	return tasks, templates
}

func stageTemplate(stage string) map[string]interface{} {
	t := map[string]interface{}{
		"name":     domain.MLStageTemplate(stage),
		"metadata": map[string]interface{}{"labels": map[string]interface{}{LabelMLStage: stage}},
		"suspend":  map[string]interface{}{},
	}
	if outs := stageOutputs[stage]; len(outs) > 0 {
		params := make([]interface{}, 0, len(outs))
		for _, o := range outs {
			params = append(params, map[string]interface{}{"name": o, "valueFrom": map[string]interface{}{"supplied": map[string]interface{}{}}})
		}
		t["outputs"] = map[string]interface{}{"parameters": params}
	}
	return t
}

// pytorchTemplate turns a PyTorchJob step into a resource template: Argo
// creates the job (owned by the Workflow) and waits for its master.
func (m *mlCompile) pytorchTemplate(s domain.Step) map[string]interface{} {
	pj := s.PyTorchJob
	env, envFrom := m.stepEnv(s)
	for _, e := range pj.Env {
		env = append(env, map[string]interface{}{"name": e.Name, "value": e.Value})
	}
	for _, name := range s.SecretRefs {
		envFrom = append(envFrom, map[string]interface{}{"secretRef": map[string]interface{}{"name": domain.SecretObjectName(name)}})
	}
	res := pj.Resources
	res.GPU = pj.GPUsPerWorker
	replica := func(n int) map[string]interface{} {
		c := map[string]interface{}{
			"name":  "pytorch", // the name the training operator expects
			"image": strings.TrimSpace(pj.Image),
			"securityContext": map[string]interface{}{
				"allowPrivilegeEscalation": false,
				"capabilities":             map[string]interface{}{"drop": []interface{}{"ALL"}},
			},
		}
		if len(pj.Command) > 0 {
			c["command"] = strs(pj.Command)
		}
		if len(pj.Args) > 0 {
			c["args"] = strs(pj.Args)
		}
		if len(env) > 0 {
			c["env"] = env
		}
		if len(envFrom) > 0 {
			c["envFrom"] = envFrom
		}
		if r := compileResources(res); r != nil {
			c["resources"] = r
		}
		podSpec := map[string]interface{}{
			"serviceAccountName":           MLTrainerServiceAccount,
			"automountServiceAccountToken": false,
			"securityContext":              map[string]interface{}{"seccompProfile": map[string]interface{}{"type": "RuntimeDefault"}},
			"containers":                   []interface{}{c},
		}
		if pj.GPUsPerWorker > 0 {
			podSpec["tolerations"] = []interface{}{GPUToleration()}
			podSpec["nodeSelector"] = GPUNodeSelector()
		}
		return map[string]interface{}{
			"replicas":      int64(n),
			"restartPolicy": "OnFailure",
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": map[string]interface{}{"kubeopera.io/step": s.Name}},
				"spec":     podSpec,
			},
		}
	}
	replicas := map[string]interface{}{"Master": replica(1)}
	if pj.Workers > 0 {
		replicas["Worker"] = replica(pj.Workers)
	}
	manifest, _ := yaml.Marshal(map[string]interface{}{
		"apiVersion": "kubeflow.org/v1",
		"kind":       "PyTorchJob",
		"metadata": map[string]interface{}{
			"generateName": "{{workflow.name}}-" + s.Name + "-",
			"labels":       map[string]interface{}{"kubeopera.io/step": s.Name, "workflows.argoproj.io/workflow": "{{workflow.name}}"},
		},
		"spec": map[string]interface{}{
			"runPolicy":           map[string]interface{}{"cleanPodPolicy": "None", "backoffLimit": int64(3)},
			"pytorchReplicaSpecs": replicas,
		},
	})
	t := map[string]interface{}{
		"name":     "step-" + s.Name,
		"metadata": map[string]interface{}{"labels": map[string]interface{}{"kubeopera.io/step": s.Name}},
		"resource": map[string]interface{}{
			"action":            "create",
			"setOwnerReference": true,
			"manifest":          string(manifest),
			"successCondition":  "status.replicaStatuses.Master.succeeded > 0",
			"failureCondition":  "status.replicaStatuses.Master.failed > 0",
		},
	}
	m.defaultRetry(&s)
	addRetryAndTimeout(t, s)
	return t
}

// MLServingRuntime maps a framework to its KServe model format.
func MLServingRuntime(framework string) string {
	switch framework {
	case domain.FrameworkTriton:
		return "triton"
	case domain.FrameworkHuggingFace:
		return "huggingface"
	default:
		return framework
	}
}

// ModelFileName is the name a single-file model artifact gets in the
// registry: the base name of the path the step wrote it to.
func ModelFileName(p string) string {
	b := path.Base(p)
	if b == "." || b == "/" || b == "" {
		return "model"
	}
	return b
}
