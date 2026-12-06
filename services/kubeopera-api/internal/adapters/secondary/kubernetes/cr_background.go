package kubernetes

import (
	"strconv"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// fluxForceAnnotation makes Flux delete and recreate an object it cannot
// update in place. A Job's pod template is immutable, so a job-on-deploy
// Job whose image or env changed is replaced -- and so runs again -- once
// per release instead of failing the Kustomization.
const fluxForceAnnotation = "kustomize.toolkit.fluxcd.io/force"

// workloadRevisionAnnotation on a job-on-deploy Job's pods records the
// models.WorkloadRevision it was built from, so status can tell whether the
// live Job belongs to the current spec.
const workloadRevisionAnnotation = "kubeopera.io/workload-revision"

// neverSchedule is a valid schedule that never fires (31 February), for
// on-demand jobs: their CronJob is also always suspended, and runs are
// started from its template.
const neverSchedule = "0 0 31 2 *"

// Labels on every background service's objects and pods, so runs, pods
// and logs can be found by app ID rather than only by name.
const (
	labelAppID   = "kubeopera.io/app-id"
	labelAppKind = "kubeopera.io/kind"
)

// cronStartingDeadlineSeconds: a run that couldn't start within five
// minutes of its time (controller down, cluster full) is skipped rather
// than started late.
const cronStartingDeadlineSeconds = 300

// backgroundAppSchema is the kubegenic schema for the background kinds:
// no Ingress, no public host. A worker is a Deployment (a ClusterIP Service
// only when it sets a port); cron and job are a CronJob; job-on-deploy is
// a Job. Env, sealed secrets and image pull secrets are wired by
// appToCRSpec exactly as for web apps.
// managedQueueStart runs the image's normal entrypoint, which drops to the
// rabbitmq user, once the Erlang cookie is owner-only again.
const managedQueueStart = "chmod 600 /var/lib/rabbitmq/.erlang.cookie 2>/dev/null; exec docker-entrypoint.sh rabbitmq-server"

func backgroundAppSchema(app *models.App) map[string]interface{} {
	kind := app.EffectiveKind()
	w := models.ApplyWorkloadDefaults(kind, app.Workload)

	container := map[string]interface{}{
		"name":  app.Name,
		"image": app.Image,
		"resources": map[string]interface{}{
			"requests": map[string]string{
				"cpu":    app.Configuration.Resources.Requests.CPU,
				"memory": app.Configuration.Resources.Requests.Memory,
			},
			"limits": map[string]string{
				"cpu":    app.Configuration.Resources.Limits.CPU,
				"memory": app.Configuration.Resources.Limits.Memory,
			},
		},
	}
	if envVars := envVarsToSchema(app.Name, app.Configuration.EnvVars); len(envVars) > 0 {
		container["env"] = envVars
	}
	if len(w.Command) > 0 {
		container["command"] = w.Command
	}
	if len(w.Args) > 0 {
		container["args"] = w.Args
	}
	port := app.Configuration.Port
	if port > 0 {
		container["ports"] = []map[string]interface{}{{"containerPort": port}}
	}

	spec := map[string]interface{}{
		"name":       app.Name,
		"namespace":  app.Namespace,
		"containers": []map[string]interface{}{container},
		"labels": map[string]string{
			labelAppID:   app.ID,
			labelAppKind: string(kind),
		},
	}
	schema := map[string]interface{}{"app": spec}

	switch kind {
	case models.AppKindWorker, models.AppKindQueueWorker:
		spec["type"] = "worker"
		addWorkerProbes(container, app, w)
		if w.GracefulShutdownSeconds != nil {
			spec["terminationGracePeriodSeconds"] = *w.GracefulShutdownSeconds
		}
		autoscaling := app.Configuration.Autoscaling
		if kind == models.AppKindQueueWorker {
			autoscaling = models.Autoscaling{} // KEDA owns the instance count
			spec["scaledObject"] = queueScaledObject(app.Name, w.Queue)
		} else {
			spec["autoscaling"] = map[string]interface{}{
				"enabled":                           autoscaling.Enabled,
				"minReplicas":                       autoscaling.Min,
				"maxReplicas":                       autoscaling.Max,
				"targetCPUUtilizationPercentage":    autoscaling.CPUTarget,
				"targetMemoryUtilizationPercentage": autoscaling.MemoryTarget,
			}
		}
		if port > 0 {
			// kubegenic's worker type renders no Service, so list the
			// resources: a ClusterIP Service for in-cluster callers only.
			spec["service"] = map[string]interface{}{"enabled": true}
			include := []string{"configmaps", "secrets", "deployment", "service", "rbac"}
			if autoscaling.Enabled {
				include = append(include, "hpa")
			}
			if kind == models.AppKindQueueWorker {
				include = append(include, "scaledobject")
			}
			schema["resources"] = map[string]interface{}{"include": include}
		}

	case models.AppKindManagedQueue:
		spec["type"] = "stateful"
		spec["service"] = map[string]interface{}{"enabled": true}
		spec["terminationGracePeriodSeconds"] = 60
		spec["securityContext"] = map[string]interface{}{"fsGroup": 999} // the image's rabbitmq user
		// fsGroup makes files on the disk group-readable each time it's mounted,
		// and Erlang refuses to start unless its cookie is owner-only, so without
		// this the queue never comes back after a restart. Seen live on 2026-11-05.
		// Also repairs a disk that has already been through it.
		container["command"] = []string{"sh", "-c", managedQueueStart}
		// The autoscaler would otherwise move it to free a node, with no warning
		// to whatever is connected. Seen live with a test broker.
		spec["podAnnotations"] = map[string]string{"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}
		container["volumeMounts"] = []map[string]interface{}{{"name": "data", "mountPath": "/var/lib/rabbitmq"}}
		container["livenessProbe"] = map[string]interface{}{
			"exec":                map[string]interface{}{"command": []string{"rabbitmq-diagnostics", "-q", "ping"}},
			"initialDelaySeconds": 60,
			"periodSeconds":       30,
			"timeoutSeconds":      20,
		}
		container["readinessProbe"] = map[string]interface{}{
			"tcpSocket":           map[string]interface{}{"port": port},
			"initialDelaySeconds": 10,
			"periodSeconds":       10,
		}
		spec["statefulSet"] = map[string]interface{}{"volumeClaimTemplates": []map[string]interface{}{{
			"name":        "data",
			"accessModes": []string{"ReadWriteOnce"},
			"resources":   map[string]string{"storage": strconv.Itoa(models.ManagedQueueDiskGB) + "Gi"},
		}}}

	case models.AppKindCron, models.AppKindJob:
		spec["type"] = "cron"
		cronJob := map[string]interface{}{
			"concurrencyPolicy":          w.ConcurrencyPolicy,
			"successfulJobsHistoryLimit": *w.KeepSucceeded,
			"failedJobsHistoryLimit":     *w.KeepFailed,
			"startingDeadlineSeconds":    cronStartingDeadlineSeconds,
			"job":                        jobSchema(w),
		}
		if kind == models.AppKindJob {
			cronJob["schedule"] = neverSchedule
			cronJob["suspend"] = true
		} else {
			cronJob["schedule"] = w.Schedule
			cronJob["suspend"] = w.Suspended
			if w.TimeZone != "" {
				cronJob["timeZone"] = w.TimeZone
			}
		}
		spec["cronJob"] = cronJob

	case models.AppKindJobOnDeploy:
		spec["type"] = "job"
		job := jobSchema(w)
		// Flux owns this Job and recreates it if it disappears, so a TTL would
		// run it again, migration included, a day after every release. It
		// stays until the next release replaces it.
		delete(job, "ttlSecondsAfterFinished")
		spec["job"] = job
		spec["annotations"] = map[string]string{fluxForceAnnotation: "enabled"}
		spec["podAnnotations"] = map[string]string{workloadRevisionAnnotation: models.WorkloadRevision(app)}
	}
	return schema
}

// jobSchema is a run's limits: retries, a wall-clock timeout, and how long
// its pods (and so its logs) are kept once it finishes.
func jobSchema(w *models.Workload) map[string]interface{} {
	job := map[string]interface{}{
		"backoffLimit":            *w.Retries,
		"activeDeadlineSeconds":   *w.TimeoutSeconds,
		"ttlSecondsAfterFinished": *w.TTLSeconds,
	}
	if w.Parallelism != nil {
		job["parallelism"] = *w.Parallelism
	}
	if w.Completions != nil {
		job["completions"] = *w.Completions
	}
	return job
}

// addWorkerProbes wires a worker's liveness check: a command or a TCP port
// from the workload, or the HTTP paths from Configuration when the worker
// serves a port. No check means the pod is only restarted when it exits.
func addWorkerProbes(container map[string]interface{}, app *models.App, w *models.Workload) {
	if hc := w.HealthCheck; hc != nil {
		switch hc.Type {
		case "exec":
			container["livenessProbe"] = map[string]interface{}{
				"exec":          map[string]interface{}{"command": hc.Command},
				"periodSeconds": 30,
			}
			return
		case "tcp":
			container["livenessProbe"] = map[string]interface{}{
				"tcpSocket":     map[string]interface{}{"port": hc.Port},
				"periodSeconds": 30,
			}
			return
		}
	}
	port := app.Configuration.Port
	if port <= 0 {
		return
	}
	checks := app.Configuration.HealthChecks
	if path := checks.Liveness.Path; path != "" {
		container["livenessProbe"] = map[string]interface{}{
			"httpGet":             map[string]interface{}{"path": path, "port": port},
			"initialDelaySeconds": checks.Liveness.InitialDelay,
			"periodSeconds":       checks.Liveness.Period,
		}
	}
	if path := checks.Readiness.Path; path != "" {
		container["readinessProbe"] = map[string]interface{}{
			"httpGet":             map[string]interface{}{"path": path, "port": port},
			"initialDelaySeconds": checks.Readiness.InitialDelay,
			"periodSeconds":       checks.Readiness.Period,
		}
	}
}

// How often the queue is looked at, and how long it must stay empty before the
// instances go, in seconds.
const (
	queuePollingSeconds  = 15
	queueCooldownSeconds = 120
)

func queueScaledObject(appName string, q *models.QueueTrigger) map[string]interface{} {
	secret := func(parameter, key string) map[string]string {
		return map[string]string{"parameter": parameter, "name": models.EnvSecretName(appName), "key": key}
	}
	var metadata map[string]string
	var secrets []map[string]string
	switch q.Type {
	case models.QueueTypeRedis:
		metadata = map[string]string{
			"listName":   q.Name,
			"listLength": strconv.Itoa(q.TargetPerInstance),
		}
		if q.TLS {
			metadata["enableTLS"] = "true"
		}
		if q.Database != 0 {
			metadata["databaseIndex"] = strconv.Itoa(q.Database)
		}
		secrets = []map[string]string{secret("address", q.ConnectionEnvKey)}
		if q.PasswordEnvKey != "" {
			secrets = append(secrets, secret("password", q.PasswordEnvKey))
		}
	default:
		metadata = map[string]string{
			"protocol":  "amqp",
			"queueName": q.Name,
			"mode":      "QueueLength",
			"value":     strconv.Itoa(q.TargetPerInstance),
		}
		secrets = []map[string]string{secret("host", q.ConnectionEnvKey)}
	}
	return map[string]interface{}{
		"enabled":         true,
		"minReplicaCount": *q.MinInstances,
		"maxReplicaCount": q.MaxInstances,
		"pollingInterval": queuePollingSeconds,
		"cooldownPeriod":  queueCooldownSeconds,
		"triggers": []map[string]interface{}{{
			"type":     q.Type,
			"metadata": metadata,
			"secrets":  secrets,
		}},
	}
}
