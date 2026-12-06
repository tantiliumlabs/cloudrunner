package services

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// Every data pipeline Workflow runs as this ServiceAccount, provisioned per
// tenant namespace with only what Argo's executor needs. User containers
// never get its token (automountServiceAccountToken: false; Argo hands it
// to the executor only).
const ExecutorServiceAccount = "data-executor"

// Spark identities in every tenant data namespace: spark-driver runs Spark
// drivers (it creates executor pods), spark-submitter runs container steps
// that call spark-submit in cluster mode. Both can manage pods, services,
// config maps and PVCs in their own namespace only.
const (
	SparkDriverServiceAccount    = "spark-driver"
	SparkSubmitterServiceAccount = "spark-submitter"
)

var (
	sparkTypes     = map[string]bool{"Python": true, "Scala": true, "Java": true, "R": true}
	sparkVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sparkMemoryRe  = regexp.MustCompile(`^[1-9][0-9]{0,5}[mg]$`)
	sparkClassRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.$]*$`)
	sparkConfKeyRe = regexp.MustCompile(`^spark\.[A-Za-z0-9_.\-]+$`)
)

// sparkConfAllowed refuses Spark settings that would change who or where
// the driver runs as: identity and namespace are KubeOpera's, and pod
// templates are files we can't inspect.
func sparkConfAllowed(key string) bool {
	return !strings.HasPrefix(key, "spark.kubernetes.authenticate") &&
		key != "spark.kubernetes.namespace" &&
		!strings.HasSuffix(key, "podTemplateFile") &&
		!strings.HasPrefix(key, "spark.kubernetes.driver.master") &&
		!strings.Contains(key, "hostNetwork")
}

// ControllerInstanceID routes Workflows to the argo-workflows-data
// controller and keeps them away from the CI controller.
const ControllerInstanceID = "kubeopera-data"

const (
	LabelInstanceID      = "workflows.argoproj.io/controller-instanceid"
	LabelTenantID        = "kubeopera.io/tenant-id"
	LabelPipelineID      = "kubeopera.io/data-pipeline-id"
	LabelPipelineVersion = "kubeopera.io/data-pipeline-version"
	LabelTriggeredBy     = "kubeopera.io/triggered-by"
	LabelManagedBy       = "app.kubernetes.io/managed-by"
	ManagedByValue       = "kubeopera-workflow-manager"
)

var (
	pipelineNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	stepNameRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	paramNameRe    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	envNameRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	durationRe     = regexp.MustCompile(`^[1-9][0-9]{0,5}(s|m|h)$`)
	placeholderRe  = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	itemRe         = regexp.MustCompile(`\{\{\s*item\s*\}\}`)
)

var retryPolicies = map[string]bool{"Always": true, "OnFailure": true, "OnError": true, "OnTransientError": true}

// Placeholders a step may use besides {{workflow.parameters.<declared>}}
// and, when fanned out, {{item}}. They reach the container as plain
// argv/env strings -- never through a shell the compiler writes.
var allowedPlaceholders = map[string]bool{
	"workflow.name": true, "workflow.uid": true, "workflow.namespace": true, "workflow.creationTimestamp": true,
}

// Limits caps per-container resources (mirrors the namespace LimitRange,
// so a pipeline that can't be scheduled is refused at save time).
type Limits struct {
	MaxCPU    resource.Quantity
	MaxMemory resource.Quantity
	// MaxGPU caps GPUs per step (ML pipelines); 0 = no GPU steps.
	MaxGPU int
}

func TemplateName(pipelineName string, version int) string {
	return fmt.Sprintf("dp-%s-v%d", pipelineName, version)
}

func CronName(pipelineName string) string { return "dp-" + pipelineName }

// PipelineLabels is the label set on every object of one pipeline version
// and on the Workflows run from it (the watcher keys on these).
func PipelineLabels(tenantID, pipelineID string, version int) map[string]string {
	return map[string]string{
		LabelManagedBy:       ManagedByValue,
		LabelInstanceID:      ControllerInstanceID,
		LabelTenantID:        tenantID,
		LabelPipelineID:      pipelineID,
		LabelPipelineVersion: strconv.Itoa(version),
	}
}

// ValidatePipelineName checks a pipeline name (it's part of every object
// name, so it must be a short DNS label).
func ValidatePipelineName(name string) error {
	if !pipelineNameRe.MatchString(name) {
		return fmt.Errorf("%w: name must be 1-40 lowercase letters, digits or '-', starting and ending alphanumeric", domain.ErrInvalid)
	}
	return nil
}

// ValidateSpec checks a form-mode spec. It returns every problem, not just
// the first, so the wizard can show them all.
func ValidateSpec(spec domain.PipelineSpec, secrets map[string]bool, limits Limits) []string {
	var errs []string
	add := func(format string, a ...interface{}) { errs = append(errs, fmt.Sprintf(format, a...)) }

	params := map[string]bool{}
	if len(spec.Parameters) > 30 {
		add("at most 30 parameters")
	}
	for _, p := range spec.Parameters {
		if !paramNameRe.MatchString(p.Name) {
			add("parameter %q: name must be letters, digits, '_' or '-'", p.Name)
		}
		if params[p.Name] {
			add("parameter %q is declared twice", p.Name)
		}
		params[p.Name] = true
		if len(p.Value) > 4096 {
			add("parameter %q: default value too long", p.Name)
		}
	}

	if len(spec.Steps) == 0 {
		add("a pipeline needs at least one step")
	}
	if len(spec.Steps) > 50 {
		add("at most 50 steps")
	}
	if spec.Parallelism < 0 || spec.Parallelism > 50 {
		add("parallelism must be between 0 and 50")
	}
	if spec.ActiveDeadlineSeconds < 0 || spec.ActiveDeadlineSeconds > 604800 {
		add("the pipeline deadline must be at most 7 days")
	}

	steps := map[string]*domain.Step{}
	for i := range spec.Steps {
		s := &spec.Steps[i]
		if !stepNameRe.MatchString(s.Name) {
			add("step %q: name must be 1-32 lowercase letters, digits or '-'", s.Name)
			continue
		}
		if steps[s.Name] != nil {
			add("step %q is declared twice", s.Name)
		}
		steps[s.Name] = s
	}

	for i := range spec.Steps {
		s := &spec.Steps[i]
		where := fmt.Sprintf("step %q", s.Name)
		switch {
		case s.Kind == domain.StepPyTorchJob && spec.ML == nil:
			add("%s: PyTorchJob steps are for ML pipelines", where)
		case s.Kind != "" && s.Kind != domain.StepContainer && s.Kind != domain.StepSpark && s.Kind != domain.StepPyTorchJob:
			add("%s: kind must be container, spark or pytorchjob", where)
		}
		img := strings.TrimSpace(s.Image)
		switch s.Kind {
		case domain.StepSpark:
			errs = append(errs, validateSparkStep(where, s)...)
		case domain.StepPyTorchJob:
			errs = append(errs, validatePyTorchStep(where, s, limits)...)
		default:
			if img == "" || len(img) > 255 || strings.ContainsAny(img, " \t\n") {
				add("%s: a container image is required", where)
			}
		}
		if spec.ML == nil && (s.Resources.GPU != 0 || s.Checkpoint) {
			add("%s: GPUs and checkpoints are for ML pipelines", where)
		}
		if len(s.Command) > 50 || len(s.Args) > 50 {
			add("%s: at most 50 command/args entries", where)
		}
		deps := map[string]bool{}
		for _, d := range s.Dependencies {
			switch {
			case d == s.Name:
				add("%s can't depend on itself", where)
			case steps[d] == nil:
				add("%s depends on unknown step %q", where, d)
			}
			deps[d] = true
		}
		fanned := s.FanOut != nil
		texts := append(append([]string{}, s.Command...), s.Args...)
		if s.Spark != nil {
			texts = append(texts, s.Spark.Arguments...)
		}
		if pj := s.PyTorchJob; pj != nil {
			texts = append(append(texts, pj.Command...), pj.Args...)
			for _, e := range pj.Env {
				texts = append(texts, e.Value)
			}
		}
		if len(s.Env) > 50 {
			add("%s: at most 50 environment variables", where)
		}
		seenEnv := map[string]bool{}
		for _, e := range s.Env {
			if !envNameRe.MatchString(e.Name) {
				add("%s: invalid environment variable name %q", where, e.Name)
			}
			if seenEnv[e.Name] {
				add("%s: environment variable %q set twice", where, e.Name)
			}
			seenEnv[e.Name] = true
			texts = append(texts, e.Value)
		}
		for _, t := range texts {
			if len(t) > 4096 {
				add("%s: a command, argument or value is longer than 4096 characters", where)
			}
			for _, m := range placeholderRe.FindAllStringSubmatch(t, -1) {
				ref := m[1]
				switch {
				case ref == "item":
					if !fanned {
						add("%s uses {{item}} but doesn't fan out", where)
					}
				case strings.HasPrefix(ref, "workflow.parameters."):
					if !params[strings.TrimPrefix(ref, "workflow.parameters.")] {
						add("%s references undeclared parameter %q", where, strings.TrimPrefix(ref, "workflow.parameters."))
					}
				case !allowedPlaceholders[ref]:
					add("%s: {{%s}} isn't supported -- use {{workflow.parameters.<name>}} or {{item}}", where, ref)
				}
			}
		}
		for _, name := range s.SecretRefs {
			if !secrets[name] {
				add("%s references unknown secret %q", where, name)
			}
		}

		outNames := map[string]bool{}
		for _, o := range s.OutputArtifacts {
			if !stepNameRe.MatchString(o.Name) {
				add("%s: invalid output artifact name %q", where, o.Name)
			}
			if outNames[o.Name] {
				add("%s: output artifact %q declared twice", where, o.Name)
			}
			outNames[o.Name] = true
			if !validPath(o.Path) {
				add("%s: output artifact %q needs an absolute path", where, o.Name)
			}
		}
		inNames := map[string]bool{}
		for _, in := range s.InputArtifacts {
			if !stepNameRe.MatchString(in.Name) {
				add("%s: invalid input artifact name %q", where, in.Name)
			}
			if inNames[in.Name] {
				add("%s: input artifact %q declared twice", where, in.Name)
			}
			inNames[in.Name] = true
			if !validPath(in.Path) {
				add("%s: input artifact %q needs an absolute path", where, in.Name)
			}
			src := steps[in.FromStep]
			switch {
			case !deps[in.FromStep]:
				add("%s: input %q comes from %q, which must be one of its dependencies", where, in.Name, in.FromStep)
			case src == nil:
			case src.FanOut != nil:
				add("%s: input %q can't come from fanned-out step %q", where, in.Name, in.FromStep)
			case !hasOutput(src, in.FromArtifact):
				add("%s: step %q has no output artifact %q", where, in.FromStep, in.FromArtifact)
			}
		}

		if s.Retry != nil {
			r := s.Retry
			if r.Limit < 0 || r.Limit > 10 {
				add("%s: retry limit must be between 0 and 10", where)
			}
			if r.Policy != "" && !retryPolicies[r.Policy] {
				add("%s: retry policy must be Always, OnFailure, OnError or OnTransientError", where)
			}
			if b := r.Backoff; b != nil {
				if b.Duration != "" && !durationRe.MatchString(b.Duration) {
					add("%s: backoff duration must look like 30s, 5m or 1h", where)
				}
				if b.MaxDuration != "" && !durationRe.MatchString(b.MaxDuration) {
					add("%s: max backoff duration must look like 30s, 5m or 1h", where)
				}
				if b.Factor < 0 || b.Factor > 10 {
					add("%s: backoff factor must be between 0 and 10", where)
				}
			}
		}
		if s.TimeoutSeconds < 0 || s.TimeoutSeconds > 86400 {
			add("%s: timeout must be at most 24h", where)
		}
		errs = append(errs, validateResources(where, s.Resources, limits)...)

		if f := s.FanOut; f != nil {
			switch {
			case len(f.Items) > 0 && f.FromStep != "":
				add("%s: fan out over a fixed list or a step's output, not both", where)
			case len(f.Items) == 0 && f.FromStep == "":
				add("%s: fan-out needs items or a source step", where)
			case len(f.Items) > 200:
				add("%s: at most 200 fan-out items", where)
			case f.FromStep != "" && !deps[f.FromStep]:
				add("%s: fans out over %q, which must be one of its dependencies", where, f.FromStep)
			}
		}
	}

	if len(errs) == 0 {
		if cycle := findCycle(spec.Steps); cycle != "" {
			add("steps form a cycle: %s", cycle)
		}
	}
	return errs
}

func validateSparkStep(where string, s *domain.Step) []string {
	var errs []string
	add := func(format string, a ...interface{}) { errs = append(errs, fmt.Sprintf(where+": "+format, a...)) }
	sp := s.Spark
	if sp == nil {
		return []string{where + ": a Spark step needs its Spark application settings"}
	}
	if !sparkTypes[sp.Type] {
		add("Spark type must be Python, Scala, Java or R")
	}
	if img := strings.TrimSpace(sp.Image); img == "" || len(img) > 255 || strings.ContainsAny(img, " \t\n") {
		add("a Spark image is required")
	}
	if f := strings.TrimSpace(sp.MainApplicationFile); f == "" || len(f) > 1024 || strings.ContainsAny(f, " \t\n") {
		add("the main application file is required (e.g. local:///app/job.py or s3a://bucket/job.py)")
	}
	if (sp.Type == "Scala" || sp.Type == "Java") && !sparkClassRe.MatchString(sp.MainClass) {
		add("Scala and Java applications need a main class")
	}
	if !sparkVersionRe.MatchString(sp.SparkVersion) {
		add("Spark version must look like 3.5.0")
	}
	for _, m := range []string{sp.DriverMemory, sp.ExecutorMemory} {
		if m != "" && !sparkMemoryRe.MatchString(m) {
			add("memory must look like 512m or 4g")
		}
	}
	if sp.DriverCores < 0 || sp.DriverCores > 16 || sp.ExecutorCores < 0 || sp.ExecutorCores > 16 {
		add("cores must be between 1 and 16")
	}
	if sp.ExecutorInstances < 0 || sp.ExecutorInstances > 50 {
		add("at most 50 executors")
	}
	if len(sp.Arguments) > 50 || len(sp.SparkConf) > 100 {
		add("too many arguments or Spark settings")
	}
	for k := range sp.SparkConf {
		if !sparkConfKeyRe.MatchString(k) || !sparkConfAllowed(k) {
			add("Spark setting %q isn't allowed", k)
		}
	}
	if len(s.InputArtifacts) > 0 || len(s.OutputArtifacts) > 0 {
		add("Spark steps read and write their data directly (e.g. s3a://), not through step artifacts")
	}
	if s.FanOut != nil {
		add("Spark steps can't fan out")
	}
	if s.SparkSubmit || len(s.Command) > 0 || len(s.Args) > 0 || len(s.Env) > 0 {
		add("command, arguments and environment belong to container steps -- use the Spark arguments")
	}
	return errs
}

func validPath(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 512 && !strings.Contains(p, "..")
}

func hasOutput(s *domain.Step, name string) bool {
	for _, o := range s.OutputArtifacts {
		if o.Name == name {
			return true
		}
	}
	return false
}

func validateResources(where string, r domain.Resources, limits Limits) []string {
	var errs []string
	check := func(label, v string, max resource.Quantity) {
		if v == "" {
			return
		}
		q, err := resource.ParseQuantity(v)
		if err != nil || q.Sign() <= 0 {
			errs = append(errs, fmt.Sprintf("%s: invalid %s %q", where, label, v))
			return
		}
		if !max.IsZero() && q.Cmp(max) > 0 {
			errs = append(errs, fmt.Sprintf("%s: %s %s exceeds the per-step maximum %s", where, label, v, max.String()))
		}
	}
	check("CPU request", r.CPURequest, limits.MaxCPU)
	check("CPU limit", r.CPULimit, limits.MaxCPU)
	check("memory request", r.MemoryRequest, limits.MaxMemory)
	check("memory limit", r.MemoryLimit, limits.MaxMemory)
	if r.GPU < 0 || (r.GPU > 0 && r.GPU > limits.MaxGPU) {
		errs = append(errs, fmt.Sprintf("%s: at most %d GPUs per step", where, limits.MaxGPU))
	}
	return errs
}

// findCycle returns a description of one dependency cycle, or "".
func findCycle(steps []domain.Step) string {
	deps := map[string][]string{}
	for _, s := range steps {
		deps[s.Name] = s.Dependencies
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(n string) string
	visit = func(n string) string {
		switch state[n] {
		case visiting:
			for i, s := range stack {
				if s == n {
					return strings.Join(append(append([]string{}, stack[i:]...), n), " → ")
				}
			}
			return n
		case done:
			return ""
		}
		state[n] = visiting
		stack = append(stack, n)
		for _, d := range deps[n] {
			if c := visit(d); c != "" {
				return c
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = done
		return ""
	}
	names := make([]string, 0, len(deps))
	for n := range deps {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if c := visit(n); c != "" {
			return c
		}
	}
	return ""
}

// CompileInput is everything Compile needs for one pipeline version.
type CompileInput struct {
	Namespace    string
	TenantID     string
	PipelineID   string
	PipelineName string
	Version      int
	Spec         domain.PipelineSpec
	// ML is the environment ML pipelines' steps are given (tracking,
	// checkpoint storage). Used only when Spec.ML is set.
	ML MLEnvironment
}

// Compile turns a (validated) form spec into a WorkflowTemplate: a `main`
// DAG with one container template per step, artifacts passed between steps
// through the namespace's default artifact repository. ForceTemplate then
// applies the identity/security fields every template gets, form or YAML.
func Compile(in CompileInput) map[string]interface{} {
	spec := in.Spec
	failFast := true
	if spec.FailFast != nil {
		failFast = *spec.FailFast
	}

	var ml *mlCompile
	if spec.ML != nil {
		ml = &mlCompile{env: in.ML, spec: spec.ML, namespace: in.Namespace, pipeline: in.PipelineName}
	}
	tasks := make([]interface{}, 0, len(spec.Steps))
	templates := []interface{}{nil} // main goes first, filled below
	for _, s := range spec.Steps {
		task := compileTask(s)
		if ml != nil {
			ml.adjustTask(task, s)
		}
		tasks = append(tasks, task)
		templates = append(templates, compileStepTemplate(s, ml))
	}
	if ml != nil {
		stageTasks, stageTemplates := ml.controlStages(spec.Steps)
		tasks = append(tasks, stageTasks...)
		templates = append(templates, stageTemplates...)
	}
	templates[0] = map[string]interface{}{
		"name": "main",
		"dag":  map[string]interface{}{"failFast": failFast, "tasks": tasks},
	}

	s := map[string]interface{}{
		"entrypoint":  "main",
		"templates":   templates,
		"podGC":       map[string]interface{}{"strategy": "OnWorkflowSuccess"},
		"ttlStrategy": map[string]interface{}{"secondsAfterCompletion": int64(604800), "secondsAfterSuccess": int64(86400)},
	}
	if len(spec.Parameters) > 0 {
		params := make([]interface{}, 0, len(spec.Parameters))
		for _, p := range spec.Parameters {
			pm := map[string]interface{}{"name": p.Name, "value": p.Value}
			if p.Description != "" {
				pm["description"] = p.Description
			}
			params = append(params, pm)
		}
		s["arguments"] = map[string]interface{}{"parameters": params}
	}
	deadline := spec.ActiveDeadlineSeconds
	if deadline == 0 {
		deadline = 86400
	}
	s["activeDeadlineSeconds"] = int64(deadline)
	if spec.Parallelism > 0 {
		s["parallelism"] = int64(spec.Parallelism)
	}
	if ml != nil {
		s["onExit"] = domain.MLStageTemplate(domain.StageFinalize)
	}

	return map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "WorkflowTemplate",
		"metadata":   map[string]interface{}{},
		"spec":       s,
	}
}

func compileTask(s domain.Step) map[string]interface{} {
	task := map[string]interface{}{"name": s.Name, "template": "step-" + s.Name}
	if len(s.Dependencies) > 0 {
		task["dependencies"] = strs(s.Dependencies)
	}
	args := map[string]interface{}{}
	if len(s.InputArtifacts) > 0 {
		arts := make([]interface{}, 0, len(s.InputArtifacts))
		for _, in := range s.InputArtifacts {
			arts = append(arts, map[string]interface{}{
				"name": in.Name,
				"from": fmt.Sprintf("{{tasks.%s.outputs.artifacts.%s}}", in.FromStep, in.FromArtifact),
			})
		}
		args["artifacts"] = arts
	}
	if f := s.FanOut; f != nil {
		if len(f.Items) > 0 {
			task["withItems"] = strs(f.Items)
		} else {
			task["withParam"] = fmt.Sprintf("{{tasks.%s.outputs.result}}", f.FromStep)
		}
		args["parameters"] = []interface{}{map[string]interface{}{"name": "item", "value": "{{item}}"}}
	}
	if len(args) > 0 {
		task["arguments"] = args
	}
	return task
}

// compileSparkTemplate turns a Spark step into a resource template: Argo
// creates the SparkApplication (owned by the Workflow, so it's cleaned up
// with it) and waits for the Spark Operator to report it done.
func compileSparkTemplate(s domain.Step) map[string]interface{} {
	sp := s.Spark
	envFrom := make([]interface{}, 0, len(s.SecretRefs))
	for _, name := range s.SecretRefs {
		envFrom = append(envFrom, map[string]interface{}{"secretRef": map[string]interface{}{"name": domain.SecretObjectName(name)}})
	}
	pod := func(cores int, memory string, extra map[string]interface{}) map[string]interface{} {
		if cores == 0 {
			cores = 1
		}
		if memory == "" {
			memory = "1g"
		}
		p := map[string]interface{}{
			"cores": int64(cores), "memory": memory, "serviceAccount": SparkDriverServiceAccount,
			"labels": map[string]interface{}{"kubeopera.io/step": s.Name},
		}
		if len(envFrom) > 0 {
			p["envFrom"] = envFrom
		}
		for k, v := range extra {
			p[k] = v
		}
		return p
	}
	instances := sp.ExecutorInstances
	if instances == 0 {
		instances = 1
	}
	spec := map[string]interface{}{
		"type":                sp.Type,
		"mode":                "cluster",
		"image":               strings.TrimSpace(sp.Image),
		"imagePullPolicy":     "IfNotPresent",
		"mainApplicationFile": strings.TrimSpace(sp.MainApplicationFile),
		"sparkVersion":        sp.SparkVersion,
		"restartPolicy":       map[string]interface{}{"type": "Never"},
		"driver":              pod(sp.DriverCores, sp.DriverMemory, nil),
		"executor":            pod(sp.ExecutorCores, sp.ExecutorMemory, map[string]interface{}{"instances": int64(instances)}),
	}
	if sp.Type == "Python" {
		spec["pythonVersion"] = "3"
	}
	if sp.MainClass != "" {
		spec["mainClass"] = sp.MainClass
	}
	if len(sp.Arguments) > 0 {
		spec["arguments"] = strs(sp.Arguments)
	}
	if len(sp.SparkConf) > 0 {
		conf := map[string]interface{}{}
		for k, v := range sp.SparkConf {
			conf[k] = v
		}
		spec["sparkConf"] = conf
	}
	manifest, _ := yaml.Marshal(map[string]interface{}{
		"apiVersion": "sparkoperator.k8s.io/v1beta2",
		"kind":       "SparkApplication",
		"metadata": map[string]interface{}{
			"generateName": "{{workflow.name}}-" + s.Name + "-",
			"labels":       map[string]interface{}{"kubeopera.io/step": s.Name, "workflows.argoproj.io/workflow": "{{workflow.name}}"},
		},
		"spec": spec,
	})
	t := map[string]interface{}{
		"name":     "step-" + s.Name,
		"metadata": map[string]interface{}{"labels": map[string]interface{}{"kubeopera.io/step": s.Name}},
		"resource": map[string]interface{}{
			"action":            "create",
			"setOwnerReference": true,
			"manifest":          string(manifest),
			"successCondition":  "status.applicationState.state == COMPLETED",
			"failureCondition":  "status.applicationState.state in (FAILED, SUBMISSION_FAILED, UNKNOWN)",
		},
	}
	addRetryAndTimeout(t, s)
	return t
}

func addRetryAndTimeout(t map[string]interface{}, s domain.Step) {
	if r := s.Retry; r != nil && r.Limit > 0 {
		rs := map[string]interface{}{"limit": strconv.Itoa(r.Limit)}
		policy := r.Policy
		if policy == "" {
			policy = "OnFailure"
		}
		rs["retryPolicy"] = policy
		if b := r.Backoff; b != nil && b.Duration != "" {
			bo := map[string]interface{}{"duration": b.Duration}
			if b.Factor > 0 {
				bo["factor"] = strconv.Itoa(b.Factor)
			}
			if b.MaxDuration != "" {
				bo["maxDuration"] = b.MaxDuration
			}
			rs["backoff"] = bo
		}
		t["retryStrategy"] = rs
	}
	if s.TimeoutSeconds > 0 {
		t["activeDeadlineSeconds"] = int64(s.TimeoutSeconds)
	}
}

func compileStepTemplate(s domain.Step, ml *mlCompile) map[string]interface{} {
	switch s.Kind {
	case domain.StepSpark:
		return compileSparkTemplate(s)
	case domain.StepPyTorchJob:
		if ml != nil { // ValidateSpec refuses PyTorchJob outside ML pipelines
			return ml.pytorchTemplate(s)
		}
	}
	sub := func(v string) string {
		if s.FanOut == nil {
			return v
		}
		return itemRe.ReplaceAllString(v, "{{inputs.parameters.item}}")
	}
	subAll := func(in []string) []interface{} {
		out := make([]interface{}, 0, len(in))
		for _, v := range in {
			out = append(out, sub(v))
		}
		return out
	}

	container := map[string]interface{}{
		"image": strings.TrimSpace(s.Image),
		"securityContext": map[string]interface{}{
			"allowPrivilegeEscalation": false,
			"capabilities":             map[string]interface{}{"drop": []interface{}{"ALL"}},
		},
	}
	if len(s.Command) > 0 {
		container["command"] = subAll(s.Command)
	}
	if len(s.Args) > 0 {
		container["args"] = subAll(s.Args)
	}
	if len(s.Env) > 0 {
		env := make([]interface{}, 0, len(s.Env))
		for _, e := range s.Env {
			env = append(env, map[string]interface{}{"name": e.Name, "value": sub(e.Value)})
		}
		container["env"] = env
	}
	if len(s.SecretRefs) > 0 {
		from := make([]interface{}, 0, len(s.SecretRefs))
		for _, name := range s.SecretRefs {
			from = append(from, map[string]interface{}{"secretRef": map[string]interface{}{"name": domain.SecretObjectName(name)}})
		}
		container["envFrom"] = from
	}
	if res := compileResources(s.Resources); res != nil {
		container["resources"] = res
	}
	if ml != nil {
		ml.addStepEnv(container, s)
	}

	t := map[string]interface{}{
		"name":      "step-" + s.Name,
		"metadata":  map[string]interface{}{"labels": map[string]interface{}{"kubeopera.io/step": s.Name}},
		"container": container,
	}
	inputs := map[string]interface{}{}
	if len(s.InputArtifacts) > 0 {
		arts := make([]interface{}, 0, len(s.InputArtifacts))
		for _, in := range s.InputArtifacts {
			arts = append(arts, map[string]interface{}{"name": in.Name, "path": in.Path})
		}
		inputs["artifacts"] = arts
	}
	if s.FanOut != nil {
		inputs["parameters"] = []interface{}{map[string]interface{}{"name": "item"}}
	}
	if len(inputs) > 0 {
		t["inputs"] = inputs
	}
	if len(s.OutputArtifacts) > 0 {
		arts := make([]interface{}, 0, len(s.OutputArtifacts))
		for _, o := range s.OutputArtifacts {
			a := map[string]interface{}{"name": o.Name, "path": o.Path}
			if ml != nil && ml.registered(s.Name, o.Name) {
				// Stored as-is (not tar.gz) so the registry can copy the
				// files a serving runtime loads, and read the scorecard.
				a["archive"] = map[string]interface{}{"none": map[string]interface{}{}}
			}
			arts = append(arts, a)
		}
		t["outputs"] = map[string]interface{}{"artifacts": arts}
	}
	if ml != nil {
		ml.addScheduling(t, s.Resources.GPU)
		ml.defaultRetry(&s)
	}
	addRetryAndTimeout(t, s)
	if s.SparkSubmit {
		// spark-submit --deploy-mode cluster creates the driver pod itself:
		// this one step gets a token for the namespace's submitter account,
		// and the env tells spark-submit which namespace/driver account to
		// use (--conf spark.kubernetes.namespace=$KUBEOPERA_NAMESPACE
		// --conf spark.kubernetes.authenticate.driver.serviceAccountName=$SPARK_DRIVER_SERVICE_ACCOUNT).
		t["serviceAccountName"] = SparkSubmitterServiceAccount
		t["automountServiceAccountToken"] = true
		env, _ := container["env"].([]interface{})
		env = append(env,
			map[string]interface{}{"name": "KUBEOPERA_NAMESPACE", "valueFrom": map[string]interface{}{"fieldRef": map[string]interface{}{"fieldPath": "metadata.namespace"}}},
			map[string]interface{}{"name": "SPARK_DRIVER_SERVICE_ACCOUNT", "value": SparkDriverServiceAccount},
		)
		container["env"] = env
	}
	return t
}

func compileResources(r domain.Resources) map[string]interface{} {
	req := map[string]interface{}{}
	lim := map[string]interface{}{}
	if r.GPU > 0 {
		// Extended resources are set as limits (the request follows).
		lim[GPUResource] = strconv.Itoa(r.GPU)
	}
	if r.CPURequest != "" {
		req["cpu"] = r.CPURequest
	}
	if r.MemoryRequest != "" {
		req["memory"] = r.MemoryRequest
	}
	if r.CPULimit != "" {
		lim["cpu"] = r.CPULimit
	}
	if r.MemoryLimit != "" {
		lim["memory"] = r.MemoryLimit
	}
	if len(req) == 0 && len(lim) == 0 {
		return nil
	}
	out := map[string]interface{}{}
	if len(req) > 0 {
		out["requests"] = req
	}
	if len(lim) > 0 {
		out["limits"] = lim
	}
	return out
}

// ForceTemplate stamps the server-owned fields onto a WorkflowTemplate,
// compiled or tenant-written: identity (name, namespace, labels), the
// executor ServiceAccount with no token for user containers, and labels on
// the Workflows and pods it creates. Anything the tenant set for these is
// overwritten, never trusted.
func ForceTemplate(obj map[string]interface{}, namespace, name string, labels map[string]string) {
	obj["apiVersion"] = "argoproj.io/v1alpha1"
	obj["kind"] = "WorkflowTemplate"
	obj["metadata"] = map[string]interface{}{
		"name":      name,
		"namespace": namespace,
		"labels":    labelMap(labels),
	}
	spec, _ := obj["spec"].(map[string]interface{})
	if spec == nil {
		spec = map[string]interface{}{}
		obj["spec"] = spec
	}
	spec["serviceAccountName"] = ExecutorServiceAccount
	spec["automountServiceAccountToken"] = false
	spec["executor"] = map[string]interface{}{"serviceAccountName": ExecutorServiceAccount}
	if _, ok := spec["securityContext"]; !ok {
		spec["securityContext"] = map[string]interface{}{"seccompProfile": map[string]interface{}{"type": "RuntimeDefault"}}
	}
	for _, key := range []string{"workflowMetadata", "podMetadata"} {
		md, _ := spec[key].(map[string]interface{})
		if md == nil {
			md = map[string]interface{}{}
		}
		l, _ := md["labels"].(map[string]interface{})
		if l == nil {
			l = map[string]interface{}{}
		}
		for k, v := range labels {
			l[k] = v
		}
		md["labels"] = l
		spec[key] = md
	}
}

// CompileCron builds the pipeline's CronWorkflow, always pointing at its
// current version's template.
func CompileCron(p *domain.DataPipeline, templateName string) map[string]interface{} {
	labels := PipelineLabels(p.TenantID, p.ID, p.CurrentVersion)
	wfLabels := labelMap(labels)
	wfLabels[LabelTriggeredBy] = "schedule"
	policy := p.ConcurrencyPolicy
	if policy == "" {
		policy = "Forbid"
	}
	spec := map[string]interface{}{
		"schedules":                  []interface{}{p.Schedule},
		"concurrencyPolicy":          policy,
		"startingDeadlineSeconds":    int64(300),
		"successfulJobsHistoryLimit": int64(3),
		"failedJobsHistoryLimit":     int64(5),
		"suspend":                    p.SchedulePaused,
		"workflowMetadata":           map[string]interface{}{"labels": wfLabels},
		"workflowSpec": map[string]interface{}{
			"workflowTemplateRef": map[string]interface{}{"name": templateName},
		},
	}
	if p.Timezone != "" {
		spec["timezone"] = p.Timezone
	}
	return map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "CronWorkflow",
		"metadata": map[string]interface{}{
			"name":      CronName(p.Name),
			"namespace": p.Namespace,
			"labels":    labelMap(labels),
		},
		"spec": spec,
	}
}

// BuildRunWorkflow is the Workflow a manual run (or the API) submits:
// nothing but a reference to the version's template and its arguments --
// the only shape the controller's templateReferencing: Strict accepts.
func BuildRunWorkflow(p *domain.DataPipeline, version int, templateName, triggeredBy string, params map[string]string) map[string]interface{} {
	labels := labelMap(PipelineLabels(p.TenantID, p.ID, version))
	labels[LabelTriggeredBy] = triggeredBy
	spec := map[string]interface{}{
		"workflowTemplateRef": map[string]interface{}{"name": templateName},
	}
	if len(params) > 0 {
		names := make([]string, 0, len(params))
		for k := range params {
			names = append(names, k)
		}
		sort.Strings(names)
		list := make([]interface{}, 0, len(names))
		for _, k := range names {
			list = append(list, map[string]interface{}{"name": k, "value": params[k]})
		}
		spec["arguments"] = map[string]interface{}{"parameters": list}
	}
	return map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata": map[string]interface{}{
			"generateName": fmt.Sprintf("dp-%s-", p.Name),
			"namespace":    p.Namespace,
			"labels":       labels,
		},
		"spec": spec,
	}
}

func labelMap(l map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(l))
	for k, v := range l {
		out[k] = v
	}
	return out
}

func strs(in []string) []interface{} {
	out := make([]interface{}, 0, len(in))
	for _, v := range in {
		out = append(out, v)
	}
	return out
}
