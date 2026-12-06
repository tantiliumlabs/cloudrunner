package generator

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/output"
	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/schema"
)

type Generator struct {
	OutDir    string
	Stdout    io.Writer
	collected map[string][]byte // non-nil when NewInMemory() used
}

func New(outDir string) *Generator {
	return &Generator{OutDir: outDir}
}

func NewStdout() *Generator {
	return &Generator{Stdout: os.Stdout}
}

// NewInMemory returns a Generator that collects all manifest bytes in memory.
// Use Manifests() to retrieve them after Generate().
func NewInMemory() *Generator {
	return &Generator{collected: make(map[string][]byte)}
}

// Manifests returns a copy of all collected manifests keyed by filename (e.g. "deployment.yaml").
func (g *Generator) Manifests() map[string][]byte {
	out := make(map[string][]byte, len(g.collected))
	for k, v := range g.collected {
		out[k] = v
	}
	return out
}

func (g *Generator) Generate(spec schema.Schema) error {
	if err := validateSpec(spec); err != nil {
		return err
	}

	app := spec.App
	baseLabels := ensureLabels(app.Labels, app.Name)

	// Always emit the target namespace, unconditionally of spec.Resources.Include
	// -- every other resource below is namespaced into app.Namespace, and
	// nothing else in the KubeOperaApp pipeline creates it inside the target
	// cluster (confirmed live: Flux's Kustomization failed outright with
	// "namespaces \"<app>\" not found" applying the very manifests this
	// generator produced). Making it part of the generated manifest set
	// keeps namespace creation declarative and GitOps-owned rather than a
	// separate imperative step -- kustomize-controller applies Namespace
	// objects before anything scoped into them.
	if app.Namespace != "" {
		if err := g.writeNamespace(app); err != nil {
			return err
		}
	}

	resources := resolveResources(app, spec.Resources)
	for _, res := range resources {
		switch strings.ToLower(res) {
		case "configmap", "configmaps":
			if err := g.writeConfigMaps(app, baseLabels); err != nil {
				return err
			}
		case "secret", "secrets":
			if err := g.writeSecrets(app, baseLabels); err != nil {
				return err
			}
		case "deployment":
			if err := g.writeDeployment(app, baseLabels); err != nil {
				return err
			}
		case "statefulset":
			if err := g.writeStatefulSet(app, baseLabels); err != nil {
				return err
			}
		case "daemonset":
			if err := g.writeDaemonSet(app, baseLabels); err != nil {
				return err
			}
		case "job":
			if err := g.writeJob(app, baseLabels); err != nil {
				return err
			}
		case "cronjob":
			if err := g.writeCronJob(app, baseLabels); err != nil {
				return err
			}
		case "service":
			if err := g.writeService(app, baseLabels); err != nil {
				return err
			}
		case "ingress":
			if err := g.writeIngress(app, baseLabels); err != nil {
				return err
			}
		case "rbac":
			if err := g.writeRBAC(app, baseLabels); err != nil {
				return err
			}
		case "hpa", "autoscaling":
			if err := g.writeHPA(app, baseLabels); err != nil {
				return err
			}
		case "scaledobject":
			if err := g.writeScaledObject(app, baseLabels); err != nil {
				return err
			}
		case "pdb", "poddisruptionbudget":
			if err := g.writePDB(app, baseLabels); err != nil {
				return err
			}
		case "pvc", "persistentvolumeclaim", "persistentvolumeclaims":
			if err := g.writePVCs(app, baseLabels); err != nil {
				return err
			}
		case "networkpolicy":
			if err := g.writeNetworkPolicy(app, baseLabels); err != nil {
				return err
			}
		case "servicemonitor":
			if err := g.writeServiceMonitor(app, baseLabels); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported resource: %s", res)
		}
	}

	return nil
}

func (g *Generator) write(path string, manifest map[string]interface{}) error {
	if g.collected != nil {
		data, err := output.Marshal(manifest)
		if err != nil {
			return err
		}
		g.collected[filepath.Base(path)] = data
		return nil
	}
	if g.Stdout != nil {
		return output.WriteYAMLTo(g.Stdout, manifest)
	}
	return output.WriteYAML(path, manifest)
}

func validateSpec(spec schema.Schema) error {
	if strings.TrimSpace(spec.App.Name) == "" {
		return errors.New("app.name is required")
	}
	if strings.TrimSpace(spec.App.Type) == "" {
		return errors.New("app.type is required")
	}
	if len(spec.App.Containers) == 0 {
		return errors.New("app.containers is required")
	}
	for _, c := range spec.App.Containers {
		if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Image) == "" {
			return errors.New("each container requires name and image")
		}
	}
	return nil
}

func ensureLabels(labels map[string]string, name string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		out[k] = v
	}
	if _, ok := out["app.kubernetes.io/name"]; !ok {
		out["app.kubernetes.io/name"] = name
	}
	return out
}

func resolveResources(app schema.AppSpec, res schema.ResourcesSpec) []string {
	if len(res.Include) > 0 {
		return res.Include
	}

	base := []string{"configmaps", "secrets", "deployment", "service", "rbac"}
	if app.ScaledObject.Enabled {
		base = append(base, "scaledobject")
	} else if app.Autoscaling.Enabled {
		base = append(base, "hpa")
	}
	if app.PodDisruptionBudget.Enabled {
		base = append(base, "pdb")
	}
	if len(app.PersistentVolumeClaims) > 0 {
		base = append(base, "pvc")
	}
	if app.NetworkPolicy.Enabled {
		base = append(base, "networkpolicy")
	}
	if app.ServiceMonitor.Enabled {
		base = append(base, "servicemonitor")
	}

	switch strings.ToLower(app.Type) {
	case "web", "api":
		return append([]string{"configmaps", "secrets", "deployment", "service", "ingress", "rbac"}, baseExtras(base)...)
	case "worker":
		return append([]string{"configmaps", "secrets", "deployment", "rbac"}, baseExtras(base)...)
	case "stateful", "database":
		return append([]string{"configmaps", "secrets", "statefulset", "service", "rbac"}, baseExtras(base)...)
	case "daemon":
		return append([]string{"configmaps", "secrets", "daemonset", "rbac"}, baseExtras(base)...)
	case "job":
		return append([]string{"configmaps", "secrets", "job", "rbac"}, baseExtrasWithout(base, "hpa")...)
	case "cron":
		return append([]string{"configmaps", "secrets", "cronjob", "rbac"}, baseExtrasWithout(base, "hpa")...)
	default:
		return base
	}
}

func baseExtras(base []string) []string {
	return baseExtrasWithout(base)
}

func baseExtrasWithout(base []string, exclude ...string) []string {
	seen := map[string]bool{}
	for _, r := range base {
		seen[r] = true
	}
	skip := map[string]bool{}
	for _, r := range exclude {
		skip[r] = true
	}
	extras := []string{}
	for _, r := range []string{"hpa", "scaledobject", "pdb", "pvc", "networkpolicy", "servicemonitor"} {
		if seen[r] && !skip[r] {
			extras = append(extras, r)
		}
	}
	return extras
}

func (g *Generator) writeNamespace(app schema.AppSpec) error {
	manifest := map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   clusterMeta(map[string]string{"app.kubernetes.io/managed-by": "kubeopera"}, app.Namespace),
	}
	return g.write(filepath.Join(g.OutDir, "namespace.yaml"), manifest)
}

func (g *Generator) writeConfigMaps(app schema.AppSpec, labels map[string]string) error {
	for _, cm := range app.ConfigMaps {
		manifest := map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   meta(app, labels, cm.Name, nil),
			"data":       cm.Data,
		}
		if err := g.write(filepath.Join(g.OutDir, fmt.Sprintf("configmap-%s.yaml", cm.Name)), manifest); err != nil {
			return err
		}
	}
	return nil
}

func (g *Generator) writeSecrets(app schema.AppSpec, labels map[string]string) error {
	for _, sec := range app.Secrets {
		manifest := map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata":   meta(app, labels, sec.Name, nil),
			"type":       defaultString(sec.Type, "Opaque"),
			"stringData": sec.Data,
		}
		if err := g.write(filepath.Join(g.OutDir, fmt.Sprintf("secret-%s.yaml", sec.Name)), manifest); err != nil {
			return err
		}
	}
	return nil
}

func (g *Generator) writeDeployment(app schema.AppSpec, labels map[string]string) error {
	ps, err := podSpec(app)
	if err != nil {
		return err
	}
	spec := map[string]interface{}{
		"replicas":             defaultReplicas(app.Replicas),
		"minReadySeconds":      optionalInt32(app.Deployment.MinReadySeconds),
		"revisionHistoryLimit": optionalInt32(app.Deployment.RevisionHistoryLimit),
		"selector":             map[string]interface{}{"matchLabels": map[string]string{"app": app.Name}},
		"template":             map[string]interface{}{"metadata": podMeta(app, labels), "spec": ps},
	}
	if len(app.Deployment.Strategy) > 0 {
		spec["strategy"] = app.Deployment.Strategy
	}
	cleanupEmptySpec(spec, []string{"minReadySeconds", "revisionHistoryLimit"})
	if app.Autoscaling.Enabled || app.ScaledObject.Enabled {
		// The HPA or KEDA sets it. Left in git, Flux puts it back on every
		// reconcile, killing an instance the HPA then has to start again, or
		// starting one for a queue that's empty.
		delete(spec, "replicas")
	}
	return g.write(filepath.Join(g.OutDir, "deployment.yaml"), map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   meta(app, labels, app.Name, nil),
		"spec":       spec,
	})
}

func (g *Generator) writeStatefulSet(app schema.AppSpec, labels map[string]string) error {
	ps, err := podSpec(app)
	if err != nil {
		return err
	}
	svcName := defaultString(app.Service.ClusterIP, app.Name)
	spec := map[string]interface{}{
		"serviceName": svcName,
		"replicas":    defaultReplicas(app.Replicas),
		"selector":    map[string]interface{}{"matchLabels": map[string]string{"app": app.Name}},
		"template":    map[string]interface{}{"metadata": podMeta(app, labels), "spec": ps},
	}
	if app.StatefulSet.PodManagementPolicy != "" {
		spec["podManagementPolicy"] = app.StatefulSet.PodManagementPolicy
	}
	if len(app.StatefulSet.UpdateStrategy) > 0 {
		spec["updateStrategy"] = app.StatefulSet.UpdateStrategy
	}
	if len(app.StatefulSet.VolumeClaimTemplates) > 0 {
		spec["volumeClaimTemplates"] = buildPVCTemplates(app.StatefulSet.VolumeClaimTemplates, labels)
	}
	return g.write(filepath.Join(g.OutDir, "statefulset.yaml"), map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "StatefulSet",
		"metadata":   meta(app, labels, app.Name, nil),
		"spec":       spec,
	})
}

func (g *Generator) writeDaemonSet(app schema.AppSpec, labels map[string]string) error {
	ps, err := podSpec(app)
	if err != nil {
		return err
	}
	return g.write(filepath.Join(g.OutDir, "daemonset.yaml"), map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "DaemonSet",
		"metadata":   meta(app, labels, app.Name, nil),
		"spec": map[string]interface{}{
			"selector": map[string]interface{}{"matchLabels": map[string]string{"app": app.Name}},
			"template": map[string]interface{}{"metadata": podMeta(app, labels), "spec": ps},
		},
	})
}

func (g *Generator) writeJob(app schema.AppSpec, labels map[string]string) error {
	ps, err := podSpec(app)
	if err != nil {
		return err
	}
	spec := map[string]interface{}{
		"parallelism":             optionalInt32(app.Job.Parallelism),
		"completions":             optionalInt32(app.Job.Completions),
		"backoffLimit":            optionalInt32(app.Job.BackoffLimit),
		"activeDeadlineSeconds":   optionalInt64(app.Job.ActiveDeadlineSeconds),
		"ttlSecondsAfterFinished": optionalInt32(app.Job.TTLSecondsAfterFinished),
		"template":                map[string]interface{}{"metadata": podMeta(app, labels), "spec": ps},
	}
	cleanupEmptySpec(spec, []string{"parallelism", "completions", "backoffLimit", "activeDeadlineSeconds", "ttlSecondsAfterFinished"})
	return g.write(filepath.Join(g.OutDir, "job.yaml"), map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   meta(app, labels, app.Name, nil),
		"spec":       spec,
	})
}

func (g *Generator) writeCronJob(app schema.AppSpec, labels map[string]string) error {
	ps, err := podSpec(app)
	if err != nil {
		return err
	}
	jobSpec := map[string]interface{}{
		"parallelism":             optionalInt32(app.CronJob.Job.Parallelism),
		"completions":             optionalInt32(app.CronJob.Job.Completions),
		"backoffLimit":            optionalInt32(app.CronJob.Job.BackoffLimit),
		"activeDeadlineSeconds":   optionalInt64(app.CronJob.Job.ActiveDeadlineSeconds),
		"ttlSecondsAfterFinished": optionalInt32(app.CronJob.Job.TTLSecondsAfterFinished),
		"template":                map[string]interface{}{"metadata": podMeta(app, labels), "spec": ps},
	}
	cleanupEmptySpec(jobSpec, []string{"parallelism", "completions", "backoffLimit", "activeDeadlineSeconds", "ttlSecondsAfterFinished"})
	cronSpec := map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata":   meta(app, labels, app.Name, nil),
	}

	cronSpec["spec"] = map[string]interface{}{
		"schedule":    defaultString(app.CronJob.Schedule, "*/5 * * * *"),
		"jobTemplate": map[string]interface{}{"spec": jobSpec},
	}
	if app.CronJob.TimeZone != "" {
		cronSpec["spec"].(map[string]interface{})["timeZone"] = app.CronJob.TimeZone
	}
	if app.CronJob.ConcurrencyPolicy != "" {
		cronSpec["spec"].(map[string]interface{})["concurrencyPolicy"] = app.CronJob.ConcurrencyPolicy
	}
	if app.CronJob.Suspend != nil {
		cronSpec["spec"].(map[string]interface{})["suspend"] = *app.CronJob.Suspend
	}
	if app.CronJob.SuccessfulJobsHistoryLimit != nil {
		cronSpec["spec"].(map[string]interface{})["successfulJobsHistoryLimit"] = *app.CronJob.SuccessfulJobsHistoryLimit
	}
	if app.CronJob.FailedJobsHistoryLimit != nil {
		cronSpec["spec"].(map[string]interface{})["failedJobsHistoryLimit"] = *app.CronJob.FailedJobsHistoryLimit
	}
	if app.CronJob.StartingDeadlineSeconds != nil {
		cronSpec["spec"].(map[string]interface{})["startingDeadlineSeconds"] = *app.CronJob.StartingDeadlineSeconds
	}

	return g.write(filepath.Join(g.OutDir, "cronjob.yaml"), cronSpec)
}

func (g *Generator) writeService(app schema.AppSpec, labels map[string]string) error {
	if !app.Service.Enabled {
		return nil
	}
	serviceSpec := map[string]interface{}{
		"type": defaultString(app.Service.Type, "ClusterIP"),
		"selector": map[string]string{
			"app": app.Name,
		},
		"ports": buildServicePorts(app),
	}
	if app.Service.Headless {
		serviceSpec["clusterIP"] = "None"
	} else if app.Service.ClusterIP != "" {
		serviceSpec["clusterIP"] = app.Service.ClusterIP
	}
	if app.Service.SessionAffinity != "" {
		serviceSpec["sessionAffinity"] = app.Service.SessionAffinity
	}
	if app.Service.ExternalTrafficPolicy != "" {
		serviceSpec["externalTrafficPolicy"] = app.Service.ExternalTrafficPolicy
	}
	if app.Service.LoadBalancerIP != "" {
		serviceSpec["loadBalancerIP"] = app.Service.LoadBalancerIP
	}
	if len(app.Service.LoadBalancerSourceRanges) > 0 {
		serviceSpec["loadBalancerSourceRanges"] = app.Service.LoadBalancerSourceRanges
	}

	manifest := map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   meta(app, mergeMaps(labels, app.Service.Labels), app.Name, app.Service.Annotations),
		"spec":       serviceSpec,
	}
	return g.write(filepath.Join(g.OutDir, "service.yaml"), manifest)
}

func (g *Generator) writeIngress(app schema.AppSpec, labels map[string]string) error {
	if !app.Ingress.Enabled {
		return nil
	}
	spec := map[string]interface{}{
		"rules": buildIngressRules(app),
	}
	if app.Ingress.ClassName != "" {
		spec["ingressClassName"] = app.Ingress.ClassName
	}
	if tls := buildIngressTLS(app); len(tls) > 0 {
		spec["tls"] = tls
	}
	manifest := map[string]interface{}{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "Ingress",
		"metadata":   meta(app, mergeMaps(labels, app.Ingress.Labels), app.Name, app.Ingress.Annotations),
		"spec":       spec,
	}
	return g.write(filepath.Join(g.OutDir, "ingress.yaml"), manifest)
}

func (g *Generator) writeRBAC(app schema.AppSpec, labels map[string]string) error {
	if !app.RBAC.Enabled {
		return nil
	}
	serviceAccountName := defaultString(app.RBAC.ServiceAccountName, app.Name)

	serviceAccount := map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ServiceAccount",
		"metadata":   meta(app, labels, serviceAccountName, nil),
	}
	if err := g.write(filepath.Join(g.OutDir, "serviceaccount.yaml"), serviceAccount); err != nil {
		return err
	}

	roleKind := "Role"
	roleBindingKind := "RoleBinding"
	roleAPI := "rbac.authorization.k8s.io/v1"
	if app.RBAC.ClusterRole {
		roleKind = "ClusterRole"
		roleBindingKind = "ClusterRoleBinding"
	}

	roleName := fmt.Sprintf("%s-role", app.Name)
	bindingName := fmt.Sprintf("%s-binding", app.Name)
	var roleMeta, bindingMeta map[string]interface{}
	if app.RBAC.ClusterRole {
		roleMeta = clusterMeta(labels, roleName)
		bindingMeta = clusterMeta(labels, bindingName)
	} else {
		roleMeta = meta(app, labels, roleName, nil)
		bindingMeta = meta(app, labels, bindingName, nil)
	}

	role := map[string]interface{}{
		"apiVersion": roleAPI,
		"kind":       roleKind,
		"metadata":   roleMeta,
		"rules":      buildRules(app),
	}
	if err := g.write(filepath.Join(g.OutDir, strings.ToLower(roleKind)+".yaml"), role); err != nil {
		return err
	}

	binding := map[string]interface{}{
		"apiVersion": roleAPI,
		"kind":       roleBindingKind,
		"metadata":   bindingMeta,
		"subjects": []map[string]interface{}{
			{
				"kind":      "ServiceAccount",
				"name":      serviceAccountName,
				"namespace": defaultString(app.Namespace, "default"),
			},
		},
		"roleRef": map[string]interface{}{
			"apiGroup": "rbac.authorization.k8s.io",
			"kind":     roleKind,
			"name":     fmt.Sprintf("%s-role", app.Name),
		},
	}
	return g.write(filepath.Join(g.OutDir, strings.ToLower(roleBindingKind)+".yaml"), binding)
}

func (g *Generator) writeHPA(app schema.AppSpec, labels map[string]string) error {
	if !app.Autoscaling.Enabled {
		return nil
	}
	max := app.Autoscaling.MaxReplicas
	if max <= 0 {
		max = 3
	}
	min := defaultMinReplicas(app.Autoscaling.MinReplicas, app.Replicas)

	metrics := app.Autoscaling.Metrics
	if len(metrics) == 0 {
		metrics = buildDefaultHPAMetrics(app)
	}

	ref := resolveHPATargetRef(app)
	manifest := map[string]interface{}{
		"apiVersion": "autoscaling/v2",
		"kind":       "HorizontalPodAutoscaler",
		"metadata":   meta(app, labels, fmt.Sprintf("%s-hpa", app.Name), nil),
		"spec": map[string]interface{}{
			"minReplicas": min,
			"maxReplicas": max,
			"scaleTargetRef": map[string]interface{}{
				"apiVersion": ref.APIVersion,
				"kind":       ref.Kind,
				"name":       ref.Name,
			},
		},
	}
	if len(metrics) > 0 {
		manifest["spec"].(map[string]interface{})["metrics"] = metrics
	}
	if len(app.Autoscaling.Behavior) > 0 {
		manifest["spec"].(map[string]interface{})["behavior"] = app.Autoscaling.Behavior
	}
	return g.write(filepath.Join(g.OutDir, "hpa.yaml"), manifest)
}

func (g *Generator) writeScaledObject(app schema.AppSpec, labels map[string]string) error {
	so := app.ScaledObject
	if !so.Enabled {
		return nil
	}
	maxReplicas := so.MaxReplicaCount
	if maxReplicas <= 0 {
		maxReplicas = 3
	}
	triggers := make([]map[string]interface{}, 0, len(so.Triggers))
	for i, t := range so.Triggers {
		trigger := map[string]interface{}{"type": t.Type, "metadata": t.Metadata}
		if len(t.Secrets) > 0 {
			name := fmt.Sprintf("%s-trigger-%d", app.Name, i)
			refs := make([]map[string]string, 0, len(t.Secrets))
			for _, s := range t.Secrets {
				refs = append(refs, map[string]string{"parameter": s.Parameter, "name": s.Name, "key": s.Key})
			}
			if err := g.write(filepath.Join(g.OutDir, fmt.Sprintf("triggerauthentication-%d.yaml", i)), map[string]interface{}{
				"apiVersion": "keda.sh/v1alpha1",
				"kind":       "TriggerAuthentication",
				"metadata":   meta(app, labels, name, nil),
				"spec":       map[string]interface{}{"secretTargetRef": refs},
			}); err != nil {
				return err
			}
			trigger["authenticationRef"] = map[string]string{"name": name}
		}
		triggers = append(triggers, trigger)
	}
	spec := map[string]interface{}{
		"scaleTargetRef":  map[string]interface{}{"name": app.Name},
		"maxReplicaCount": maxReplicas,
		"triggers":        triggers,
	}
	if so.MinReplicaCount != nil {
		spec["minReplicaCount"] = *so.MinReplicaCount
	}
	if so.PollingInterval != nil {
		spec["pollingInterval"] = *so.PollingInterval
	}
	if so.CooldownPeriod != nil {
		spec["cooldownPeriod"] = *so.CooldownPeriod
	}
	return g.write(filepath.Join(g.OutDir, "scaledobject.yaml"), map[string]interface{}{
		"apiVersion": "keda.sh/v1alpha1",
		"kind":       "ScaledObject",
		"metadata":   meta(app, labels, app.Name, nil),
		"spec":       spec,
	})
}

func (g *Generator) writePDB(app schema.AppSpec, labels map[string]string) error {
	if !app.PodDisruptionBudget.Enabled {
		return nil
	}
	manifest := map[string]interface{}{
		"apiVersion": "policy/v1",
		"kind":       "PodDisruptionBudget",
		"metadata":   meta(app, labels, fmt.Sprintf("%s-pdb", app.Name), nil),
		"spec": map[string]interface{}{
			"selector": map[string]interface{}{
				"matchLabels": map[string]string{"app": app.Name},
			},
		},
	}
	if app.PodDisruptionBudget.MinAvailable != "" {
		manifest["spec"].(map[string]interface{})["minAvailable"] = app.PodDisruptionBudget.MinAvailable
	} else if app.PodDisruptionBudget.MaxUnavailable != "" {
		manifest["spec"].(map[string]interface{})["maxUnavailable"] = app.PodDisruptionBudget.MaxUnavailable
	} else {
		manifest["spec"].(map[string]interface{})["minAvailable"] = "1"
	}
	return g.write(filepath.Join(g.OutDir, "pdb.yaml"), manifest)
}

func (g *Generator) writePVCs(app schema.AppSpec, labels map[string]string) error {
	if len(app.PersistentVolumeClaims) == 0 {
		return nil
	}
	for _, pvc := range app.PersistentVolumeClaims {
		manifest := map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "PersistentVolumeClaim",
			"metadata":   meta(app, labels, pvc.Name, nil),
			"spec":       buildPVCSpec(pvc),
		}
		if err := g.write(filepath.Join(g.OutDir, fmt.Sprintf("pvc-%s.yaml", pvc.Name)), manifest); err != nil {
			return err
		}
	}
	return nil
}

func (g *Generator) writeNetworkPolicy(app schema.AppSpec, labels map[string]string) error {
	if !app.NetworkPolicy.Enabled {
		return nil
	}
	podSelector := app.NetworkPolicy.PodSelector
	if len(podSelector) == 0 && len(app.NetworkPolicy.PodSelectorMatchExpressions) == 0 {
		podSelector = map[string]string{"app": app.Name}
	}
	manifest := map[string]interface{}{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata":   meta(app, labels, fmt.Sprintf("%s-network-policy", app.Name), nil),
		"spec": map[string]interface{}{
			"podSelector": buildLabelSelector(podSelector, app.NetworkPolicy.PodSelectorMatchExpressions),
		},
	}
	if len(app.NetworkPolicy.PolicyTypes) > 0 {
		manifest["spec"].(map[string]interface{})["policyTypes"] = app.NetworkPolicy.PolicyTypes
	}
	if len(app.NetworkPolicy.Ingress) > 0 {
		manifest["spec"].(map[string]interface{})["ingress"] = buildNetworkPolicyRules(app.NetworkPolicy.Ingress, true)
	}
	if len(app.NetworkPolicy.Egress) > 0 {
		manifest["spec"].(map[string]interface{})["egress"] = buildNetworkPolicyRules(app.NetworkPolicy.Egress, false)
	}
	return g.write(filepath.Join(g.OutDir, "networkpolicy.yaml"), manifest)
}

func (g *Generator) writeServiceMonitor(app schema.AppSpec, labels map[string]string) error {
	if !app.ServiceMonitor.Enabled {
		return nil
	}
	selector := app.ServiceMonitor.Selector
	if len(selector) == 0 {
		selector = map[string]string{"app": app.Name}
	}
	manifest := map[string]interface{}{
		"apiVersion": "monitoring.coreos.com/v1",
		"kind":       "ServiceMonitor",
		"metadata":   meta(app, mergeMaps(labels, app.ServiceMonitor.Labels), fmt.Sprintf("%s-servicemonitor", app.Name), app.ServiceMonitor.Annotations),
		"spec": map[string]interface{}{
			"selector":  map[string]interface{}{"matchLabels": selector},
			"endpoints": buildServiceMonitorEndpoints(app.ServiceMonitor.Endpoints, app),
		},
	}
	if app.ServiceMonitor.NamespaceSelector.Any {
		manifest["spec"].(map[string]interface{})["namespaceSelector"] = map[string]interface{}{"any": true}
	} else if len(app.ServiceMonitor.NamespaceSelector.MatchNames) > 0 {
		manifest["spec"].(map[string]interface{})["namespaceSelector"] = map[string]interface{}{
			"matchNames": app.ServiceMonitor.NamespaceSelector.MatchNames,
		}
	}
	return g.write(filepath.Join(g.OutDir, "servicemonitor.yaml"), manifest)
}

func buildRules(app schema.AppSpec) []schema.PolicyRule {
	if len(app.RBAC.Rules) > 0 {
		return app.RBAC.Rules
	}
	return []schema.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"configmaps", "secrets", "pods"},
			Verbs:     []string{"get", "list", "watch"},
		},
	}
}

func buildServicePorts(app schema.AppSpec) []map[string]interface{} {
	if len(app.Service.Ports) > 0 {
		ports := make([]map[string]interface{}, 0, len(app.Service.Ports))
		for _, p := range app.Service.Ports {
			ports = append(ports, map[string]interface{}{
				"name":       defaultString(p.Name, fmt.Sprintf("port-%d", p.Port)),
				"port":       p.Port,
				"targetPort": defaultInt32(p.TargetPort, p.Port),
				"protocol":   defaultString(p.Protocol, "TCP"),
			})
		}
		return ports
	}
	var ports []map[string]interface{}
	for _, c := range app.Containers {
		for _, p := range c.Ports {
			ports = append(ports, map[string]interface{}{
				"name":       defaultString(p.Name, fmt.Sprintf("port-%d", p.ContainerPort)),
				"port":       p.ContainerPort,
				"targetPort": p.ContainerPort,
				"protocol":   defaultString(p.Protocol, "TCP"),
			})
		}
	}
	return ports
}

func buildIngressRules(app schema.AppSpec) []map[string]interface{} {
	specPaths := app.Ingress.Paths
	if len(specPaths) == 0 {
		// A K8s Ingress rule requires at least one path -- confirmed live:
		// an enabled Ingress with no explicit Paths produced
		// "spec.rules[0].http.paths: Required value" and Flux's
		// Kustomization dry-run rejected it outright. Default to a
		// catch-all "/" routed at the app's own service, matching this
		// generator's existing per-field defaulting (path/pathType/port
		// below already default when a path entry omits them).
		specPaths = []schema.IngressPath{{}}
	}
	paths := make([]map[string]interface{}, 0, len(specPaths))
	for _, p := range specPaths {
		paths = append(paths, map[string]interface{}{
			"path":     defaultString(p.Path, "/"),
			"pathType": defaultString(p.PathType, "Prefix"),
			"backend": map[string]interface{}{
				"service": map[string]interface{}{
					"name": app.Name,
					"port": map[string]interface{}{"number": defaultInt32(p.ServicePort, defaultServicePort(app))},
				},
			},
		})
	}
	return []map[string]interface{}{
		{
			"host": defaultString(app.Ingress.Host, "example.local"),
			"http": map[string]interface{}{"paths": paths},
		},
	}
}

func buildIngressTLS(app schema.AppSpec) []map[string]interface{} {
	if len(app.Ingress.TLS) == 0 {
		return nil
	}
	tls := make([]map[string]interface{}, 0, len(app.Ingress.TLS))
	for _, t := range app.Ingress.TLS {
		tls = append(tls, map[string]interface{}{
			"hosts":      t.Hosts,
			"secretName": t.SecretName,
		})
	}
	return tls
}

func meta(app schema.AppSpec, labels map[string]string, name string, annotations map[string]string) map[string]interface{} {
	m := map[string]interface{}{
		"name":   name,
		"labels": labels,
	}
	if app.Namespace != "" {
		m["namespace"] = app.Namespace
	}
	if len(app.Annotations) > 0 || len(annotations) > 0 {
		m["annotations"] = mergeMaps(app.Annotations, annotations)
	}
	return m
}

func clusterMeta(labels map[string]string, name string) map[string]interface{} {
	return map[string]interface{}{
		"name":   name,
		"labels": labels,
	}
}

func podLabels(labels map[string]string, appName string) map[string]string {
	out := map[string]string{"app": appName}
	for k, v := range labels {
		out[k] = v
	}
	return out
}

func podMeta(app schema.AppSpec, labels map[string]string) map[string]interface{} {
	m := map[string]interface{}{"labels": podLabels(labels, app.Name)}
	if len(app.PodAnnotations) > 0 {
		m["annotations"] = app.PodAnnotations
	}
	return m
}

func podSpec(app schema.AppSpec) (map[string]interface{}, error) {
	containers := make([]map[string]interface{}, 0, len(app.Containers))
	for _, c := range app.Containers {
		containers = append(containers, containerSpec(c))
	}

	spec := map[string]interface{}{
		"containers": containers,
	}
	if len(app.InitContainers) > 0 {
		initContainers := make([]map[string]interface{}, 0, len(app.InitContainers))
		for _, c := range app.InitContainers {
			initContainers = append(initContainers, containerSpec(c))
		}
		spec["initContainers"] = initContainers
	}
	if len(app.ImagePullSecrets) > 0 {
		secrets := make([]map[string]interface{}, 0, len(app.ImagePullSecrets))
		for _, name := range app.ImagePullSecrets {
			secrets = append(secrets, map[string]interface{}{"name": name})
		}
		spec["imagePullSecrets"] = secrets
	}
	if len(app.NodeSelector) > 0 {
		spec["nodeSelector"] = app.NodeSelector
	}
	if len(app.Tolerations) > 0 {
		tolerations := make([]map[string]interface{}, 0, len(app.Tolerations))
		for _, t := range app.Tolerations {
			entry := map[string]interface{}{
				"key":      t.Key,
				"operator": t.Operator,
				"value":    t.Value,
				"effect":   t.Effect,
			}
			if t.TolerationSeconds != nil {
				entry["tolerationSeconds"] = *t.TolerationSeconds
			}
			tolerations = append(tolerations, entry)
		}
		spec["tolerations"] = tolerations
	}
	if len(app.TopologySpreadConstraints) > 0 {
		spec["topologySpreadConstraints"] = buildTopologySpreadConstraints(app.TopologySpreadConstraints)
	}
	if len(app.Affinity) > 0 {
		spec["affinity"] = app.Affinity
	}
	if app.SecurityContext != nil {
		spec["securityContext"] = buildPodSecurityContext(app.SecurityContext)
	}
	if app.HostNetwork {
		spec["hostNetwork"] = true
	}
	if app.DNSPolicy != "" {
		spec["dnsPolicy"] = app.DNSPolicy
	}
	if app.TerminationGracePeriodSeconds != nil {
		spec["terminationGracePeriodSeconds"] = *app.TerminationGracePeriodSeconds
	}
	// A Job's pods must not use the default Always (the API server rejects
	// the Job outright); retries come from backoffLimit, not kubelet restarts.
	switch strings.ToLower(app.Type) {
	case "job", "cron":
		spec["restartPolicy"] = "Never"
	}
	if len(app.Volumes) > 0 {
		vols, err := buildVolumes(app)
		if err != nil {
			return nil, err
		}
		spec["volumes"] = vols
	}
	if app.RBAC.Enabled {
		spec["serviceAccountName"] = defaultString(app.RBAC.ServiceAccountName, app.Name)
	}
	return spec, nil
}

func containerSpec(c schema.ContainerSpec) map[string]interface{} {
	container := map[string]interface{}{
		"name":  c.Name,
		"image": c.Image,
	}
	if c.ImagePullPolicy != "" {
		container["imagePullPolicy"] = c.ImagePullPolicy
	}
	if c.WorkingDir != "" {
		container["workingDir"] = c.WorkingDir
	}
	if len(c.Command) > 0 {
		container["command"] = c.Command
	}
	if len(c.Args) > 0 {
		container["args"] = c.Args
	}
	if len(c.Ports) > 0 {
		ports := make([]map[string]interface{}, 0, len(c.Ports))
		for _, p := range c.Ports {
			ports = append(ports, map[string]interface{}{
				"name":          defaultString(p.Name, fmt.Sprintf("port-%d", p.ContainerPort)),
				"containerPort": p.ContainerPort,
				"protocol":      defaultString(p.Protocol, "TCP"),
			})
		}
		container["ports"] = ports
	}
	if len(c.Env) > 0 {
		env := make([]map[string]interface{}, 0, len(c.Env))
		for _, e := range c.Env {
			entry := map[string]interface{}{"name": e.Name}
			if e.ValueFrom != nil {
				entry["valueFrom"] = buildValueFrom(e.ValueFrom)
			} else {
				entry["value"] = e.Value
			}
			env = append(env, entry)
		}
		container["env"] = env
	}
	if len(c.EnvFrom) > 0 {
		container["envFrom"] = buildEnvFrom(c.EnvFrom)
	}
	if len(c.VolumeMounts) > 0 {
		mounts := make([]map[string]interface{}, 0, len(c.VolumeMounts))
		for _, m := range c.VolumeMounts {
			mount := map[string]interface{}{
				"name":      m.Name,
				"mountPath": m.MountPath,
			}
			if m.SubPath != "" {
				mount["subPath"] = m.SubPath
			}
			if m.ReadOnly {
				mount["readOnly"] = true
			}
			mounts = append(mounts, mount)
		}
		container["volumeMounts"] = mounts
	}
	if c.LivenessProbe != nil {
		container["livenessProbe"] = buildProbe(c.LivenessProbe)
	}
	if c.ReadinessProbe != nil {
		container["readinessProbe"] = buildProbe(c.ReadinessProbe)
	}
	if c.StartupProbe != nil {
		container["startupProbe"] = buildProbe(c.StartupProbe)
	}
	if c.Lifecycle != nil {
		container["lifecycle"] = buildLifecycle(c.Lifecycle)
	}
	if c.SecurityContext != nil {
		container["securityContext"] = buildContainerSecurityContext(c.SecurityContext)
	}
	if res := buildResources(c.Resources); len(res) > 0 {
		container["resources"] = res
	}
	return container
}

func buildResources(r schema.ResourceRequests) map[string]interface{} {
	res := map[string]interface{}{}
	if r.Requests.CPU != "" || r.Requests.Memory != "" {
		req := map[string]string{}
		if r.Requests.CPU != "" {
			req["cpu"] = r.Requests.CPU
		}
		if r.Requests.Memory != "" {
			req["memory"] = r.Requests.Memory
		}
		res["requests"] = req
	}
	if r.Limits.CPU != "" || r.Limits.Memory != "" {
		lim := map[string]string{}
		if r.Limits.CPU != "" {
			lim["cpu"] = r.Limits.CPU
		}
		if r.Limits.Memory != "" {
			lim["memory"] = r.Limits.Memory
		}
		res["limits"] = lim
	}
	return res
}

func buildValueFrom(v *schema.EnvValueFrom) map[string]interface{} {
	if v.ConfigMapKeyRef != nil {
		return map[string]interface{}{
			"configMapKeyRef": map[string]interface{}{
				"name": v.ConfigMapKeyRef.Name,
				"key":  v.ConfigMapKeyRef.Key,
			},
		}
	}
	if v.SecretKeyRef != nil {
		return map[string]interface{}{
			"secretKeyRef": map[string]interface{}{
				"name": v.SecretKeyRef.Name,
				"key":  v.SecretKeyRef.Key,
			},
		}
	}
	return nil
}

func buildEnvFrom(entries []schema.EnvFromSource) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(entries))
	for _, e := range entries {
		item := map[string]interface{}{}
		if e.Prefix != "" {
			item["prefix"] = e.Prefix
		}
		if e.ConfigMapRef != nil {
			ref := map[string]interface{}{"name": e.ConfigMapRef.Name}
			if e.ConfigMapRef.Optional != nil {
				ref["optional"] = *e.ConfigMapRef.Optional
			}
			item["configMapRef"] = ref
		}
		if e.SecretRef != nil {
			ref := map[string]interface{}{"name": e.SecretRef.Name}
			if e.SecretRef.Optional != nil {
				ref["optional"] = *e.SecretRef.Optional
			}
			item["secretRef"] = ref
		}
		result = append(result, item)
	}
	return result
}

func buildProbe(p *schema.Probe) map[string]interface{} {
	probe := map[string]interface{}{}
	if p.InitialDelaySeconds > 0 {
		probe["initialDelaySeconds"] = p.InitialDelaySeconds
	}
	if p.PeriodSeconds > 0 {
		probe["periodSeconds"] = p.PeriodSeconds
	}
	if p.TimeoutSeconds > 0 {
		probe["timeoutSeconds"] = p.TimeoutSeconds
	}
	if p.SuccessThreshold > 0 {
		probe["successThreshold"] = p.SuccessThreshold
	}
	if p.FailureThreshold > 0 {
		probe["failureThreshold"] = p.FailureThreshold
	}
	if p.HTTPGet != nil {
		probe["httpGet"] = buildHTTPGet(p.HTTPGet)
	}
	if p.TCPSocket != nil {
		probe["tcpSocket"] = map[string]interface{}{"port": p.TCPSocket.Port}
	}
	if p.Exec != nil {
		probe["exec"] = map[string]interface{}{"command": p.Exec.Command}
	}
	return probe
}

func buildHTTPGet(h *schema.HTTPGetAction) map[string]interface{} {
	entry := map[string]interface{}{
		"path":   defaultString(h.Path, "/"),
		"port":   h.Port,
		"scheme": defaultString(h.Scheme, "HTTP"),
	}
	if len(h.HTTPHeaders) > 0 {
		headers := make([]map[string]interface{}, 0, len(h.HTTPHeaders))
		for _, header := range h.HTTPHeaders {
			headers = append(headers, map[string]interface{}{"name": header.Name, "value": header.Value})
		}
		entry["httpHeaders"] = headers
	}
	return entry
}

func buildLifecycle(l *schema.Lifecycle) map[string]interface{} {
	result := map[string]interface{}{}
	if l.PostStart != nil {
		result["postStart"] = buildHandler(l.PostStart)
	}
	if l.PreStop != nil {
		result["preStop"] = buildHandler(l.PreStop)
	}
	return result
}

func buildHandler(h *schema.Handler) map[string]interface{} {
	result := map[string]interface{}{}
	if h.HTTPGet != nil {
		result["httpGet"] = buildHTTPGet(h.HTTPGet)
	}
	if h.TCPSocket != nil {
		result["tcpSocket"] = map[string]interface{}{"port": h.TCPSocket.Port}
	}
	if h.Exec != nil {
		result["exec"] = map[string]interface{}{"command": h.Exec.Command}
	}
	return result
}

func buildContainerSecurityContext(c *schema.ContainerSecurityContext) map[string]interface{} {
	ctx := map[string]interface{}{}
	if c.RunAsUser != nil {
		ctx["runAsUser"] = *c.RunAsUser
	}
	if c.RunAsGroup != nil {
		ctx["runAsGroup"] = *c.RunAsGroup
	}
	if c.RunAsNonRoot != nil {
		ctx["runAsNonRoot"] = *c.RunAsNonRoot
	}
	if c.ReadOnlyRootFilesystem != nil {
		ctx["readOnlyRootFilesystem"] = *c.ReadOnlyRootFilesystem
	}
	if c.AllowPrivilegeEscalation != nil {
		ctx["allowPrivilegeEscalation"] = *c.AllowPrivilegeEscalation
	}
	if c.Capabilities != nil {
		caps := map[string]interface{}{}
		if len(c.Capabilities.Add) > 0 {
			caps["add"] = c.Capabilities.Add
		}
		if len(c.Capabilities.Drop) > 0 {
			caps["drop"] = c.Capabilities.Drop
		}
		ctx["capabilities"] = caps
	}
	return ctx
}

func buildPodSecurityContext(c *schema.PodSecurityContext) map[string]interface{} {
	ctx := map[string]interface{}{}
	if c.RunAsUser != nil {
		ctx["runAsUser"] = *c.RunAsUser
	}
	if c.RunAsGroup != nil {
		ctx["runAsGroup"] = *c.RunAsGroup
	}
	if c.RunAsNonRoot != nil {
		ctx["runAsNonRoot"] = *c.RunAsNonRoot
	}
	if c.FSGroup != nil {
		ctx["fsGroup"] = *c.FSGroup
	}
	if len(c.SupplementalGroups) > 0 {
		ctx["supplementalGroups"] = c.SupplementalGroups
	}
	return ctx
}

func buildVolumes(app schema.AppSpec) ([]map[string]interface{}, error) {
	vols := make([]map[string]interface{}, 0, len(app.Volumes))
	for _, v := range app.Volumes {
		vol := map[string]interface{}{"name": v.Name}
		switch strings.ToLower(v.Type) {
		case "configmap":
			vol["configMap"] = map[string]interface{}{"name": v.Config["name"]}
		case "secret":
			vol["secret"] = map[string]interface{}{"secretName": v.Config["name"]}
		case "emptydir", "":
			vol["emptyDir"] = map[string]interface{}{}
		case "pvc":
			vol["persistentVolumeClaim"] = map[string]interface{}{"claimName": v.Config["claimName"]}
		default:
			return nil, fmt.Errorf("unsupported volume type %q for volume %q", v.Type, v.Name)
		}
		vols = append(vols, vol)
	}
	return vols, nil
}

func buildPVCSpec(pvc schema.PersistentVolumeClaimSpec) map[string]interface{} {
	accessModes := pvc.AccessModes
	if len(accessModes) == 0 {
		accessModes = []string{"ReadWriteOnce"}
	}
	spec := map[string]interface{}{
		"accessModes": accessModes,
		"resources": map[string]interface{}{
			"requests": map[string]string{
				"storage": pvc.Resources.Storage,
			},
		},
	}
	if pvc.StorageClassName != "" {
		spec["storageClassName"] = pvc.StorageClassName
	}
	if pvc.VolumeMode != "" {
		spec["volumeMode"] = pvc.VolumeMode
	}
	return spec
}

func buildNetworkPolicyRules(rules []schema.NetworkPolicyRule, isIngress bool) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(rules))
	for _, rule := range rules {
		entry := map[string]interface{}{}
		peers := rule.To
		if isIngress {
			peers = rule.From
		}
		if len(peers) > 0 {
			entryKey := "to"
			if isIngress {
				entryKey = "from"
			}
			entry[entryKey] = buildNetworkPolicyPeers(peers)
		}
		if len(rule.Ports) > 0 {
			entry["ports"] = buildNetworkPolicyPorts(rule.Ports)
		}
		result = append(result, entry)
	}
	return result
}

func buildNetworkPolicyPeers(peers []schema.NetworkPolicyPeer) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(peers))
	for _, peer := range peers {
		entry := map[string]interface{}{}
		if len(peer.PodSelector) > 0 || len(peer.PodSelectorMatchExpressions) > 0 {
			entry["podSelector"] = buildLabelSelector(peer.PodSelector, peer.PodSelectorMatchExpressions)
		}
		if len(peer.NamespaceSelector) > 0 || len(peer.NamespaceSelectorMatchExpressions) > 0 {
			entry["namespaceSelector"] = buildLabelSelector(peer.NamespaceSelector, peer.NamespaceSelectorMatchExpressions)
		}
		if peer.IPBlock != nil {
			ipBlock := map[string]interface{}{"cidr": peer.IPBlock.CIDR}
			if len(peer.IPBlock.Except) > 0 {
				ipBlock["except"] = peer.IPBlock.Except
			}
			entry["ipBlock"] = ipBlock
		}
		result = append(result, entry)
	}
	return result
}

func buildNetworkPolicyPorts(ports []schema.NetworkPolicyPort) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(ports))
	for _, port := range ports {
		entry := map[string]interface{}{}
		if port.Protocol != "" {
			entry["protocol"] = port.Protocol
		}
		if port.Port > 0 {
			entry["port"] = port.Port
		}
		result = append(result, entry)
	}
	return result
}

func buildServiceMonitorEndpoints(endpoints []schema.ServiceMonitorEndpoint, app schema.AppSpec) []map[string]interface{} {
	if len(endpoints) == 0 {
		return []map[string]interface{}{
			{
				"path":     "/metrics",
				"interval": "30s",
			},
		}
	}
	result := make([]map[string]interface{}, 0, len(endpoints))
	for _, e := range endpoints {
		entry := map[string]interface{}{}
		if e.Port != "" {
			entry["port"] = e.Port
		} else if e.TargetPort > 0 {
			entry["targetPort"] = e.TargetPort
		}
		if e.Path != "" {
			entry["path"] = e.Path
		}
		if e.Interval != "" {
			entry["interval"] = e.Interval
		}
		if e.ScrapeTimeout != "" {
			entry["scrapeTimeout"] = e.ScrapeTimeout
		}
		if e.Scheme != "" {
			entry["scheme"] = e.Scheme
		}
		if e.HonorLabels != nil {
			entry["honorLabels"] = *e.HonorLabels
		}
		if e.BearerTokenFile != "" {
			entry["bearerTokenFile"] = e.BearerTokenFile
		}
		if e.BasicAuth != nil {
			entry["basicAuth"] = buildBasicAuth(e.BasicAuth)
		}
		if e.TLSConfig != nil {
			entry["tlsConfig"] = buildServiceMonitorTLSConfig(e.TLSConfig)
		}
		if len(e.Relabelings) > 0 {
			entry["relabelings"] = e.Relabelings
		}
		result = append(result, entry)
	}
	return result
}

func buildLabelSelector(labels map[string]string, expressions []schema.LabelSelectorRequirement) map[string]interface{} {
	selector := map[string]interface{}{}
	if len(labels) > 0 {
		selector["matchLabels"] = labels
	}
	if len(expressions) > 0 {
		items := make([]map[string]interface{}, 0, len(expressions))
		for _, expr := range expressions {
			entry := map[string]interface{}{
				"key":      expr.Key,
				"operator": expr.Operator,
			}
			if len(expr.Values) > 0 {
				entry["values"] = expr.Values
			}
			items = append(items, entry)
		}
		selector["matchExpressions"] = items
	}
	return selector
}

func buildBasicAuth(auth *schema.BasicAuthSpec) map[string]interface{} {
	result := map[string]interface{}{}
	if auth.Username != nil {
		result["username"] = map[string]interface{}{
			"name": auth.Username.Name,
			"key":  auth.Username.Key,
		}
	}
	if auth.Password != nil {
		result["password"] = map[string]interface{}{
			"name": auth.Password.Name,
			"key":  auth.Password.Key,
		}
	}
	return result
}

func buildServiceMonitorTLSConfig(cfg *schema.ServiceMonitorTLSConfig) map[string]interface{} {
	result := map[string]interface{}{}
	if cfg.CAFile != "" {
		result["caFile"] = cfg.CAFile
	}
	if cfg.CertFile != "" {
		result["certFile"] = cfg.CertFile
	}
	if cfg.KeyFile != "" {
		result["keyFile"] = cfg.KeyFile
	}
	if cfg.ServerName != "" {
		result["serverName"] = cfg.ServerName
	}
	if cfg.InsecureSkipVerify != nil {
		result["insecureSkipVerify"] = *cfg.InsecureSkipVerify
	}
	return result
}

func buildPVCTemplates(pvcs []schema.PersistentVolumeClaimSpec, labels map[string]string) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(pvcs))
	for _, pvc := range pvcs {
		result = append(result, map[string]interface{}{
			"metadata": map[string]interface{}{
				"name":   pvc.Name,
				"labels": labels,
			},
			"spec": buildPVCSpec(pvc),
		})
	}
	return result
}

func buildTopologySpreadConstraints(constraints []schema.TopologySpreadConstraint) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(constraints))
	for _, c := range constraints {
		entry := map[string]interface{}{
			"maxSkew":           c.MaxSkew,
			"topologyKey":       c.TopologyKey,
			"whenUnsatisfiable": c.WhenUnsatisfiable,
		}
		if len(c.LabelSelector) > 0 {
			entry["labelSelector"] = map[string]interface{}{"matchLabels": c.LabelSelector}
		}
		result = append(result, entry)
	}
	return result
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func defaultInt32(value, fallback int32) int32 {
	if value == 0 {
		return fallback
	}
	return value
}

func defaultReplicas(value *int32) int32 {
	if value == nil || *value <= 0 {
		return 1
	}
	return *value
}

func defaultServicePort(app schema.AppSpec) int32 {
	if len(app.Service.Ports) > 0 && app.Service.Ports[0].Port > 0 {
		return app.Service.Ports[0].Port
	}
	if len(app.Containers) > 0 && len(app.Containers[0].Ports) > 0 {
		return app.Containers[0].Ports[0].ContainerPort
	}
	return 80
}

func defaultMinReplicas(min *int32, replicas *int32) int32 {
	if min != nil && *min > 0 {
		return *min
	}
	if replicas != nil && *replicas > 0 {
		return *replicas
	}
	return 1
}

func resolveHPATargetRef(app schema.AppSpec) schema.HPATargetRef {
	if app.Autoscaling.TargetRef.Name != "" {
		return app.Autoscaling.TargetRef
	}
	ref := schema.HPATargetRef{
		APIVersion: "apps/v1",
		Name:       app.Name,
		Kind:       "Deployment",
	}
	switch strings.ToLower(app.Type) {
	case "stateful", "database":
		ref.Kind = "StatefulSet"
	case "daemon":
		ref.Kind = "DaemonSet"
	case "job", "cron":
		ref.Kind = "Job"
	}
	return ref
}

func buildDefaultHPAMetrics(app schema.AppSpec) []map[string]interface{} {
	metrics := []map[string]interface{}{}
	if app.Autoscaling.TargetCPUUtilizationPercentage != nil {
		metrics = append(metrics, map[string]interface{}{
			"type": "Resource",
			"resource": map[string]interface{}{
				"name": "cpu",
				"target": map[string]interface{}{
					"type":               "Utilization",
					"averageUtilization": *app.Autoscaling.TargetCPUUtilizationPercentage,
				},
			},
		})
	}
	if app.Autoscaling.TargetMemoryUtilizationPercentage != nil {
		metrics = append(metrics, map[string]interface{}{
			"type": "Resource",
			"resource": map[string]interface{}{
				"name": "memory",
				"target": map[string]interface{}{
					"type":               "Utilization",
					"averageUtilization": *app.Autoscaling.TargetMemoryUtilizationPercentage,
				},
			},
		})
	}
	return metrics
}

func optionalInt32(value *int32) interface{} {
	if value == nil {
		return nil
	}
	return *value
}

func optionalInt64(value *int64) interface{} {
	if value == nil {
		return nil
	}
	return *value
}

func cleanupEmptySpec(spec map[string]interface{}, keys []string) {
	for _, key := range keys {
		if spec[key] == nil {
			delete(spec, key)
		}
	}
}

func mergeMaps(base map[string]string, overlay map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}
