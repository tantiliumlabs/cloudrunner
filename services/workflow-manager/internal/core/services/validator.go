package services

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"
)

// ValidateInput is the context a WorkflowTemplate is checked against.
type ValidateInput struct {
	Namespace string
	// Secrets are the tenant's registered DataSecret names; the only
	// Secrets a template may reference are their ds-<name> objects.
	Secrets map[string]bool
	Limits  Limits
	// ML admits what only ML pipelines may use: GPU limits, the GPU pool's
	// exact toleration and node selector, PyTorchJob resources and the
	// namespace's ML Secrets (MLflow, ML storage).
	ML bool
}

// Allowlists. Anything not listed is refused -- new Argo fields stay off
// until someone has looked at what they let a tenant do.
var (
	allowedSpecKeys = keys("entrypoint", "arguments", "templates", "parallelism", "activeDeadlineSeconds",
		"onExit", "podGC", "ttlStrategy", "retryStrategy", "podMetadata", "workflowMetadata", "metrics",
		"hooks", "synchronization", "volumes", "serviceAccountName", "executor", "automountServiceAccountToken",
		"securityContext", "templateDefaults", "archiveLogs", "artifactGC")
	allowedTemplateKeys = keys("name", "inputs", "outputs", "container", "script", "dag", "steps", "suspend",
		"containerSet", "retryStrategy", "activeDeadlineSeconds", "timeout", "metadata", "parallelism",
		"failFast", "synchronization", "metrics", "archiveLocation", "volumes", "initContainers", "sidecars",
		"daemon", "hooks", "resource", "serviceAccountName", "automountServiceAccountToken",
		"nodeSelector", "tolerations") // only ever the GPU pool's (walkForbidden)
	templateTypes        = []string{"container", "script", "dag", "steps", "suspend", "containerSet", "resource"}
	allowedResourceKeys  = keys("action", "manifest", "successCondition", "failureCondition", "setOwnerReference")
	allowedContainerKeys = keys("name", "image", "command", "args", "env", "envFrom", "resources", "volumeMounts",
		"workingDir", "securityContext", "source", "dependencies", "mirrorVolumeMounts", "imagePullPolicy")
	allowedContainerSecurity = keys("runAsUser", "runAsGroup", "runAsNonRoot", "readOnlyRootFilesystem",
		"allowPrivilegeEscalation", "capabilities", "seccompProfile")
	allowedPodSecurity = keys("runAsUser", "runAsGroup", "runAsNonRoot", "fsGroup", "supplementalGroups", "seccompProfile")
	// Keys whose value is a {name, key} Secret selector somewhere in an
	// artifact location or env var.
	secretSelectorKeys = keys("accessKeySecret", "secretKeySecret", "sessionTokenSecret", "usernameSecret",
		"passwordSecret", "sshPrivateKeySecret", "tokenSecret", "clientCertSecret", "clientKeySecret",
		"caSecret", "serviceAccountKeySecret", "accountKeySecret", "secretKeyRef", "secretRef",
		"clientIDSecret", "clientSecretSecret", "tokenURLSecret")
	// Never allowed anywhere in the document, whatever the nesting.
	forbiddenAnywhere = keys("hostPath", "hostNetwork", "hostPID", "hostIPC", "podSpecPatch", "nodeSelector",
		"tolerations", "affinity", "priorityClassName", "schedulerName", "volumeClaimTemplates",
		"persistentVolumeClaim", "configMapKeyRef", "configMapRef", "memoize")
)

func keys(k ...string) map[string]bool {
	m := make(map[string]bool, len(k))
	for _, s := range k {
		m[s] = true
	}
	return m
}

// ValidateTemplate checks a forced WorkflowTemplate (see ForceTemplate)
// against the allowlists. It runs on tenant YAML and, as a self-check, on
// everything Compile produces. Returns every problem found.
func ValidateTemplate(obj map[string]interface{}, in ValidateInput) []string {
	v := &templateValidator{in: in}
	v.validate(obj)
	sort.Strings(v.errs)
	return v.errs
}

type templateValidator struct {
	in      ValidateInput
	errs    []string
	volumes map[string]bool
}

func (v *templateValidator) addf(format string, a ...interface{}) {
	v.errs = append(v.errs, fmt.Sprintf(format, a...))
}

func (v *templateValidator) validate(obj map[string]interface{}) {
	if obj["apiVersion"] != "argoproj.io/v1alpha1" || obj["kind"] != "WorkflowTemplate" {
		v.addf("must be an argoproj.io/v1alpha1 WorkflowTemplate")
		return
	}
	md, _ := obj["metadata"].(map[string]interface{})
	if md == nil || md["namespace"] != v.in.Namespace {
		v.addf("metadata.namespace must be %s", v.in.Namespace)
	}
	spec, ok := obj["spec"].(map[string]interface{})
	if !ok {
		v.addf("spec is required")
		return
	}

	v.walkForbidden("", obj)

	for k := range spec {
		if !allowedSpecKeys[k] {
			v.addf("spec.%s isn't allowed", k)
		}
	}
	if spec["serviceAccountName"] != ExecutorServiceAccount {
		v.addf("spec.serviceAccountName must be %s", ExecutorServiceAccount)
	}
	if spec["automountServiceAccountToken"] != false {
		v.addf("spec.automountServiceAccountToken must be false")
	}
	if ex, _ := spec["executor"].(map[string]interface{}); ex == nil || ex["serviceAccountName"] != ExecutorServiceAccount || len(ex) != 1 {
		v.addf("spec.executor must be {serviceAccountName: %s}", ExecutorServiceAccount)
	}
	if sc, ok := spec["securityContext"].(map[string]interface{}); ok {
		v.checkKeys("spec.securityContext", sc, allowedPodSecurity)
		v.checkSeccomp("spec.securityContext", sc)
	}

	v.volumes = map[string]bool{}
	v.checkVolumes("spec.volumes", spec["volumes"])

	entry, _ := spec["entrypoint"].(string)
	templates, _ := spec["templates"].([]interface{})
	if len(templates) == 0 {
		v.addf("spec.templates is empty")
	}
	if len(templates) > 100 {
		v.addf("at most 100 templates")
	}
	names := map[string]bool{}
	for i, raw := range templates {
		t, ok := raw.(map[string]interface{})
		if !ok {
			v.addf("spec.templates[%d] must be an object", i)
			continue
		}
		name, _ := t["name"].(string)
		if name == "" {
			v.addf("spec.templates[%d] needs a name", i)
		}
		names[name] = true
		v.checkTemplate(fmt.Sprintf("template %q", name), t)
	}
	if entry == "" || !names[entry] {
		v.addf("spec.entrypoint must name one of the templates")
	}
	if td, ok := spec["templateDefaults"].(map[string]interface{}); ok {
		v.checkTemplateBody("spec.templateDefaults", td)
	}
}

func (v *templateValidator) checkTemplate(where string, t map[string]interface{}) {
	for k := range t {
		if !allowedTemplateKeys[k] {
			v.addf("%s: %s isn't allowed", where, k)
		}
	}
	n := 0
	for _, k := range templateTypes {
		if _, ok := t[k]; ok {
			n++
		}
	}
	if n != 1 {
		v.addf("%s must be exactly one of container, script, dag, steps, suspend, containerSet or a SparkApplication/PyTorchJob resource (http and plugin templates aren't allowed)", where)
	}
	// A template may run as the Spark submitter (and only that, with its
	// token) so spark-submit can create its driver; nothing else.
	sa, hasSA := t["serviceAccountName"]
	automount, hasAutomount := t["automountServiceAccountToken"]
	switch {
	case hasSA && sa != SparkSubmitterServiceAccount:
		v.addf("%s: serviceAccountName may only be %s", where, SparkSubmitterServiceAccount)
	case hasSA && automount != true:
		v.addf("%s: the %s account needs automountServiceAccountToken: true", where, SparkSubmitterServiceAccount)
	case !hasSA && hasAutomount && automount != false:
		v.addf("%s: automountServiceAccountToken is only allowed with the %s account", where, SparkSubmitterServiceAccount)
	}
	if r, ok := t["resource"].(map[string]interface{}); ok {
		if v.in.ML && isTrainingManifest(r) {
			v.checkTrainingResource(where+".resource", r)
		} else {
			v.checkSparkResource(where+".resource", r)
		}
	}
	v.checkTemplateBody(where, t)
}

// checkSparkResource admits exactly one kind of resource template: creating
// a SparkApplication in the tenant's own namespace, run by the namespace's
// spark-driver account, owned by the Workflow.
func (v *templateValidator) checkSparkResource(where string, r map[string]interface{}) {
	v.checkKeys(where, r, allowedResourceKeys)
	if r["action"] != "create" {
		v.addf("%s: only action create is allowed", where)
	}
	if r["setOwnerReference"] != true {
		v.addf("%s: setOwnerReference must be true (the SparkApplication is cleaned up with its Workflow)", where)
	}
	raw, _ := r["manifest"].(string)
	var m map[string]interface{}
	if err := yaml.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		v.addf("%s: the manifest must be a single YAML object", where)
		return
	}
	if m["apiVersion"] != "sparkoperator.k8s.io/v1beta2" || m["kind"] != "SparkApplication" {
		v.addf("%s: only sparkoperator.k8s.io/v1beta2 SparkApplication resources are allowed", where)
		return
	}
	if md, _ := m["metadata"].(map[string]interface{}); md != nil {
		if ns, ok := md["namespace"]; ok && ns != v.in.Namespace {
			v.addf("%s: a SparkApplication must stay in %s", where, v.in.Namespace)
		}
	}
	spec, _ := m["spec"].(map[string]interface{})
	if spec == nil {
		v.addf("%s: the SparkApplication needs a spec", where)
		return
	}
	for _, role := range []string{"driver", "executor"} {
		pod, _ := spec[role].(map[string]interface{})
		sa, set := pod["serviceAccount"]
		if (role == "driver" || set) && sa != SparkDriverServiceAccount {
			v.addf("%s: spec.%s.serviceAccount must be %s", where, role, SparkDriverServiceAccount)
		}
	}
	if conf, ok := spec["sparkConf"].(map[string]interface{}); ok {
		for k := range conf {
			if !sparkConfAllowed(k) {
				v.addf("%s: Spark setting %s isn't allowed", where, k)
			}
		}
	}
	v.checkVolumes(where+".spec.volumes", spec["volumes"])
	v.walkForbidden(where+".manifest", m)
}

func (v *templateValidator) checkTemplateBody(where string, t map[string]interface{}) {
	v.checkVolumes(where+".volumes", t["volumes"])
	if c, ok := t["container"].(map[string]interface{}); ok {
		v.checkContainer(where+".container", c)
	}
	if c, ok := t["script"].(map[string]interface{}); ok {
		v.checkContainer(where+".script", c)
	}
	for _, key := range []string{"initContainers", "sidecars"} {
		list, _ := t[key].([]interface{})
		for i, raw := range list {
			if c, ok := raw.(map[string]interface{}); ok {
				v.checkContainer(fmt.Sprintf("%s.%s[%d]", where, key, i), c)
			}
		}
	}
	if cs, ok := t["containerSet"].(map[string]interface{}); ok {
		list, _ := cs["containers"].([]interface{})
		for i, raw := range list {
			if c, ok := raw.(map[string]interface{}); ok {
				v.checkContainer(fmt.Sprintf("%s.containerSet.containers[%d]", where, i), c)
			}
		}
	}
	if al, ok := t["archiveLocation"].(map[string]interface{}); ok {
		for k := range al {
			if k != "archiveLogs" {
				v.addf("%s.archiveLocation may only set archiveLogs", where)
			}
		}
	}
}

func (v *templateValidator) checkContainer(where string, c map[string]interface{}) {
	v.checkKeys(where, c, allowedContainerKeys)
	if img, _ := c["image"].(string); strings.TrimSpace(img) == "" {
		v.addf("%s.image is required", where)
	}
	if sc, ok := c["securityContext"].(map[string]interface{}); ok {
		v.checkKeys(where+".securityContext", sc, allowedContainerSecurity)
		if sc["allowPrivilegeEscalation"] == true {
			v.addf("%s: allowPrivilegeEscalation isn't allowed", where)
		}
		if caps, ok := sc["capabilities"].(map[string]interface{}); ok {
			for k := range caps {
				if k != "drop" {
					v.addf("%s: capabilities may only be dropped", where)
				}
			}
		}
		v.checkSeccomp(where+".securityContext", sc)
	}
	if env, ok := c["env"].([]interface{}); ok {
		for _, raw := range env {
			e, _ := raw.(map[string]interface{})
			vf, _ := e["valueFrom"].(map[string]interface{})
			for k := range vf {
				if k != "secretKeyRef" && k != "fieldRef" && k != "resourceFieldRef" {
					v.addf("%s: env valueFrom.%s isn't allowed", where, k)
				}
			}
		}
	}
	if mounts, ok := c["volumeMounts"].([]interface{}); ok {
		for _, raw := range mounts {
			m, _ := raw.(map[string]interface{})
			name, _ := m["name"].(string)
			if !v.volumes[name] {
				v.addf("%s mounts undeclared volume %q", where, name)
			}
		}
	}
	if res, ok := c["resources"].(map[string]interface{}); ok {
		for _, section := range []string{"requests", "limits"} {
			m, _ := res[section].(map[string]interface{})
			for k, raw := range m {
				val := fmt.Sprint(raw)
				q, err := resource.ParseQuantity(val)
				if err != nil {
					v.addf("%s: invalid resources.%s.%s %q", where, section, k, val)
					continue
				}
				var max resource.Quantity
				switch {
				case k == "cpu":
					max = v.in.Limits.MaxCPU
				case k == "memory":
					max = v.in.Limits.MaxMemory
				case k == GPUResource && v.in.ML:
					max = *resource.NewQuantity(int64(v.in.Limits.MaxGPU), resource.DecimalSI)
					if v.in.Limits.MaxGPU == 0 {
						v.addf("%s: GPUs aren't available on this installation", where)
						continue
					}
				default:
					v.addf("%s: resources.%s.%s isn't allowed", where, section, k)
					continue
				}
				if !max.IsZero() && q.Cmp(max) > 0 {
					v.addf("%s: resources.%s.%s %s exceeds the per-step maximum %s", where, section, k, val, max.String())
				}
			}
		}
	}
}

func (v *templateValidator) checkVolumes(where string, raw interface{}) {
	list, _ := raw.([]interface{})
	for i, r := range list {
		vol, _ := r.(map[string]interface{})
		name, _ := vol["name"].(string)
		if name == "" {
			v.addf("%s[%d] needs a name", where, i)
			continue
		}
		v.volumes[name] = true
		for k, val := range vol {
			switch k {
			case "name", "emptyDir":
			case "secret":
				sec, _ := val.(map[string]interface{})
				v.checkSecretName(fmt.Sprintf("%s[%d].secret", where, i), sec["secretName"])
			default:
				v.addf("%s[%d]: only emptyDir and secret volumes are allowed", where, i)
			}
		}
	}
}

func (v *templateValidator) checkSeccomp(where string, sc map[string]interface{}) {
	if sp, ok := sc["seccompProfile"].(map[string]interface{}); ok && sp["type"] != "RuntimeDefault" {
		v.addf("%s.seccompProfile must be RuntimeDefault", where)
	}
}

func (v *templateValidator) checkKeys(where string, m map[string]interface{}, allowed map[string]bool) {
	for k := range m {
		if !allowed[k] {
			v.addf("%s.%s isn't allowed", where, k)
		}
	}
}

func (v *templateValidator) checkSecretName(where string, raw interface{}) {
	name, _ := raw.(string)
	if v.in.ML && (name == MLflowSecretName || name == MLStorageSecretName ||
		(strings.HasPrefix(name, "ml-endpoint-") && strings.HasSuffix(name, "-staging"))) {
		return
	}
	if !strings.HasPrefix(name, "ds-") || !v.in.Secrets[strings.TrimPrefix(name, "ds-")] {
		v.addf("%s references Secret %q, which isn't one of this tenant's data secrets", where, name)
	}
}

// walkForbidden checks the whole document for constructs that are never
// allowed and for every Secret reference, wherever they're nested.
func (v *templateValidator) walkForbidden(path string, node interface{}) {
	switch n := node.(type) {
	case map[string]interface{}:
		for k, val := range n {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if forbiddenAnywhere[k] {
				if v.in.ML && isGPUScheduling(k, val) {
					continue
				}
				v.addf("%s isn't allowed", p)
			}
			if k == "privileged" && val == true {
				v.addf("%s: privileged containers aren't allowed", p)
			}
			if secretSelectorKeys[k] {
				if sel, ok := val.(map[string]interface{}); ok {
					v.checkSecretName(p, sel["name"])
				}
			}
			v.walkForbidden(p, val)
		}
	case []interface{}:
		for i, val := range n {
			v.walkForbidden(fmt.Sprintf("%s[%d]", path, i), val)
		}
	}
}

// isGPUScheduling reports whether a nodeSelector / tolerations value is
// exactly the GPU pool's -- the one scheduling constraint ML templates may
// carry (it can only send a pod to the GPU nodes, nowhere else).
func isGPUScheduling(key string, val interface{}) bool {
	switch key {
	case "nodeSelector":
		m, ok := val.(map[string]interface{})
		return ok && len(m) == 1 && m[GPUPoolLabel] == GPUPoolValue
	case "tolerations":
		list, ok := val.([]interface{})
		if !ok || len(list) != 1 {
			return false
		}
		t, ok := list[0].(map[string]interface{})
		if !ok || len(t) != 4 {
			return false
		}
		for k, want := range GPUToleration() {
			if t[k] != want {
				return false
			}
		}
		return true
	}
	return false
}

func isTrainingManifest(r map[string]interface{}) bool {
	raw, _ := r["manifest"].(string)
	var m map[string]interface{}
	if yaml.Unmarshal([]byte(raw), &m) != nil {
		return false
	}
	return m["apiVersion"] == "kubeflow.org/v1" && m["kind"] == "PyTorchJob"
}

var allowedTrainingPodKeys = keys("serviceAccountName", "automountServiceAccountToken", "securityContext",
	"containers", "tolerations", "nodeSelector", "volumes")

// checkTrainingResource admits creating a kubeflow.org/v1 PyTorchJob in the
// tenant's namespace whose replicas run as ml-trainer without a token.
func (v *templateValidator) checkTrainingResource(where string, r map[string]interface{}) {
	v.checkKeys(where, r, allowedResourceKeys)
	if r["action"] != "create" {
		v.addf("%s: only action create is allowed", where)
	}
	if r["setOwnerReference"] != true {
		v.addf("%s: setOwnerReference must be true (the job is cleaned up with its Workflow)", where)
	}
	raw, _ := r["manifest"].(string)
	var m map[string]interface{}
	if err := yaml.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		v.addf("%s: the manifest must be a single YAML object", where)
		return
	}
	if md, _ := m["metadata"].(map[string]interface{}); md != nil {
		if ns, ok := md["namespace"]; ok && ns != v.in.Namespace {
			v.addf("%s: a PyTorchJob must stay in %s", where, v.in.Namespace)
		}
	}
	spec, _ := m["spec"].(map[string]interface{})
	replicas, _ := spec["pytorchReplicaSpecs"].(map[string]interface{})
	if len(replicas) == 0 {
		v.addf("%s: the PyTorchJob needs pytorchReplicaSpecs", where)
		return
	}
	for role, raw := range replicas {
		rw := fmt.Sprintf("%s.%s", where, role)
		if role != "Master" && role != "Worker" {
			v.addf("%s: only Master and Worker replicas are allowed", rw)
			continue
		}
		rs, _ := raw.(map[string]interface{})
		tmpl, _ := rs["template"].(map[string]interface{})
		pod, _ := tmpl["spec"].(map[string]interface{})
		if pod == nil {
			v.addf("%s: needs a pod template", rw)
			continue
		}
		v.checkKeys(rw+".template.spec", pod, allowedTrainingPodKeys)
		if pod["serviceAccountName"] != MLTrainerServiceAccount {
			v.addf("%s: serviceAccountName must be %s", rw, MLTrainerServiceAccount)
		}
		if pod["automountServiceAccountToken"] != false {
			v.addf("%s: automountServiceAccountToken must be false", rw)
		}
		if sc, ok := pod["securityContext"].(map[string]interface{}); ok {
			v.checkKeys(rw+".securityContext", sc, allowedPodSecurity)
			v.checkSeccomp(rw+".securityContext", sc)
		}
		v.checkVolumes(rw+".volumes", pod["volumes"])
		list, _ := pod["containers"].([]interface{})
		for i, c := range list {
			if cm, ok := c.(map[string]interface{}); ok {
				v.checkContainer(fmt.Sprintf("%s.containers[%d]", rw, i), cm)
			}
		}
	}
	v.walkForbidden(where+".manifest", m)
}
