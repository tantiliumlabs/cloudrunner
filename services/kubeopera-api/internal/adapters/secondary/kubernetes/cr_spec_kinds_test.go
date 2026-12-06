package kubernetes

import (
	"encoding/json"
	"flag"
	appsv1 "k8s.io/api/apps/v1"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// goldenWebApp exercises every web-app branch of appToCRSpec: probes, TLS
// with the default issuer, autoscaling targets, plain and sealed env vars,
// a private registry and a pinned Tenant CR.
func goldenWebApp() *models.App {
	return &models.App{
		ID: "app-123", Name: "shop", Namespace: "shop", Image: "ghcr.io/acme/shop:1.2.3",
		Cluster: "Acme Prod", CloudSpaceID: "cs-abcdef12-3456", TenantCRName: "cs-abcdef12-prod",
		Configuration: models.Configuration{
			Port: 8080,
			TLS:  true,
			Resources: models.Resources{
				Requests: models.ResourceSpec{CPU: "250m", Memory: "256Mi"},
				Limits:   models.ResourceSpec{CPU: "500m", Memory: "512Mi"},
			},
			Autoscaling: models.Autoscaling{Enabled: true, Min: 2, Max: 5, CPUTarget: 70, MemoryTarget: 80},
			EnvVars: []models.EnvVar{
				{Key: "MODE", Value: "prod"},
				{Key: "API_KEY", IsSecret: true, Sealed: "AgSEALED"},
			},
			HealthChecks: models.HealthChecks{
				Liveness:  models.HealthCheck{Path: "/healthz", InitialDelay: 10, Period: 15},
				Readiness: models.HealthCheck{Path: "/ready", InitialDelay: 5, Period: 10},
			},
		},
	}
}

func goldenConfig() *config.Config {
	return &config.Config{
		FluxGitURL: "ssh://git@github.com/acme/gitops.git", FluxGitBranch: "main",
		FluxGitSecretRef: "flux-git", FluxGitSecretNamespace: "flux-system", FluxInterval: "1m",
	}
}

// TestWebCRSpecUnchanged pins the web app's CR spec to what it was before
// app kinds existed: background services must not change a single field of
// an existing app's manifest. Regenerate only for an intended web change:
// go test ./internal/adapters/secondary/kubernetes -run TestWebCRSpecUnchanged -update
func TestWebCRSpecUnchanged(t *testing.T) {
	got, err := json.MarshalIndent(appToCRSpec(goldenWebApp(), goldenConfig(), "shop-registry"), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "web_cr_spec.golden.json")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(append(got, '\n')) != string(want) {
		t.Fatalf("web CR spec changed:\n%s", got)
	}
}

func backgroundApp(kind models.AppKind, w *models.Workload) *models.App {
	app := goldenWebApp()
	app.Name, app.Namespace = "report", "report"
	app.Kind = kind
	app.Workload = models.ApplyWorkloadDefaults(kind, w)
	app.Configuration.Port = 0
	app.Configuration.TLS = false
	app.Configuration.HealthChecks = models.HealthChecks{}
	app.Configuration.Autoscaling = models.Autoscaling{}
	return app
}

// specApp round-trips the CR spec through JSON so tests read it the way
// the API server stores it.
func specApp(t *testing.T, app *models.App) (map[string]interface{}, map[string]interface{}, string) {
	t.Helper()
	raw, err := json.Marshal(appToCRSpec(app, goldenConfig(), ""))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]interface{}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec, spec["schema"].(map[string]interface{})["app"].(map[string]interface{}), string(raw)
}

func TestBackgroundKindsHaveNoPublicAddress(t *testing.T) {
	for _, kind := range []models.AppKind{models.AppKindWorker, models.AppKindCron, models.AppKindJob, models.AppKindJobOnDeploy} {
		w := &models.Workload{Command: []string{"sh", "-c"}, Args: []string{"run"}}
		if kind == models.AppKindCron {
			w.Schedule = "0 2 * * *"
		}
		spec, app, raw := specApp(t, backgroundApp(kind, w))
		if _, ok := app["ingress"]; ok {
			t.Errorf("%s: has an ingress", kind)
		}
		if _, ok := app["service"]; ok {
			t.Errorf("%s: has a service without a port", kind)
		}
		c := app["containers"].([]interface{})[0].(map[string]interface{})
		if _, ok := c["ports"]; ok {
			t.Errorf("%s: container port without one configured", kind)
		}
		if c["command"].([]interface{})[0] != "sh" || c["args"].([]interface{})[0] != "run" {
			t.Errorf("%s: command/args not wired: %+v", kind, c)
		}
		labels := app["labels"].(map[string]interface{})
		if labels[labelAppID] != "app-123" || labels[labelAppKind] != string(kind) {
			t.Errorf("%s: labels %+v", kind, labels)
		}
		if strings.Contains(raw, "AgSEALED") {
			t.Errorf("%s: sealed value in the CR", kind)
		}
		if spec["envSecret"] == nil || app["podAnnotations"] == nil {
			t.Errorf("%s: sealed env not wired", kind)
		}
		if spec["tenantCRName"] != "cs-abcdef12-prod" {
			t.Errorf("%s: tenantCRName lost", kind)
		}
	}
}

func TestWorkerSchema(t *testing.T) {
	_, app, _ := specApp(t, backgroundApp(models.AppKindWorker, &models.Workload{
		HealthCheck: &models.WorkloadHealthCheck{Type: "exec", Command: []string{"cat", "/tmp/alive"}},
	}))
	if app["type"] != "worker" || app["terminationGracePeriodSeconds"].(float64) != 30 {
		t.Fatalf("worker: %+v", app)
	}
	c := app["containers"].([]interface{})[0].(map[string]interface{})
	probe := c["livenessProbe"].(map[string]interface{})
	if probe["exec"].(map[string]interface{})["command"].([]interface{})[1] != "/tmp/alive" {
		t.Fatalf("exec probe: %+v", probe)
	}

	withPort := backgroundApp(models.AppKindWorker, nil)
	withPort.Configuration.Port = 9090
	spec, app, _ := specApp(t, withPort)
	if app["service"].(map[string]interface{})["enabled"] != true {
		t.Fatal("worker with a port has no service")
	}
	include := spec["schema"].(map[string]interface{})["resources"].(map[string]interface{})["include"].([]interface{})
	if !containsAll(include, "deployment", "service") || containsAll(include, "ingress") {
		t.Fatalf("worker resources: %v", include)
	}
}

func TestCronSchema(t *testing.T) {
	_, app, _ := specApp(t, backgroundApp(models.AppKindCron, &models.Workload{
		Schedule: "*/15 * * * *", TimeZone: "Europe/London", Suspended: true,
	}))
	cron := app["cronJob"].(map[string]interface{})
	job := cron["job"].(map[string]interface{})
	if app["type"] != "cron" || cron["schedule"] != "*/15 * * * *" || cron["timeZone"] != "Europe/London" ||
		cron["suspend"] != true || cron["concurrencyPolicy"] != "Forbid" ||
		cron["successfulJobsHistoryLimit"].(float64) != 3 || cron["failedJobsHistoryLimit"].(float64) != 5 {
		t.Fatalf("cron: %+v", cron)
	}
	if job["backoffLimit"].(float64) != 2 || job["activeDeadlineSeconds"].(float64) != 3600 || job["ttlSecondsAfterFinished"].(float64) != 86400 {
		t.Fatalf("job limits: %+v", job)
	}
	if _, ok := app["autoscaling"]; ok {
		t.Fatal("cron has autoscaling")
	}
}

func TestOnDemandJobNeverFiresOnItsOwn(t *testing.T) {
	_, app, _ := specApp(t, backgroundApp(models.AppKindJob, &models.Workload{Schedule: "* * * * *", Suspended: false}))
	cron := app["cronJob"].(map[string]interface{})
	if cron["schedule"] != neverSchedule || cron["suspend"] != true {
		t.Fatalf("on-demand job: %+v", cron)
	}
}

func TestJobOnDeployIsReplacedEachRelease(t *testing.T) {
	_, app, _ := specApp(t, backgroundApp(models.AppKindJobOnDeploy, nil))
	if app["type"] != "job" || app["annotations"].(map[string]interface{})[fluxForceAnnotation] != "enabled" {
		t.Fatalf("job-on-deploy: %+v", app)
	}
	job := app["job"].(map[string]interface{})
	if job["backoffLimit"].(float64) != 2 {
		t.Fatalf("job-on-deploy limits: %+v", job)
	}
	// Flux would recreate the Job after a TTL, running it again.
	if _, ok := job["ttlSecondsAfterFinished"]; ok {
		t.Fatalf("job-on-deploy has a TTL: %+v", job)
	}
	// Both revisions on the same pods: the sealed env's and the release's.
	annotations := app["podAnnotations"].(map[string]interface{})
	source := backgroundApp(models.AppKindJobOnDeploy, nil)
	if annotations[workloadRevisionAnnotation] != models.WorkloadRevision(source) || annotations[envSecretRevisionAnnotation] == nil {
		t.Fatalf("pod annotations: %+v", annotations)
	}
}

func TestOnlyReleaseJobsCarryAWorkloadRevision(t *testing.T) {
	for _, kind := range []models.AppKind{models.AppKindWorker, models.AppKindCron, models.AppKindJob} {
		w := &models.Workload{Schedule: "0 2 * * *"}
		_, app, _ := specApp(t, backgroundApp(kind, w))
		if _, ok := app["podAnnotations"].(map[string]interface{})[workloadRevisionAnnotation]; ok {
			t.Errorf("%s has a workload revision", kind)
		}
	}
}

func containsAll(list []interface{}, want ...string) bool {
	for _, w := range want {
		found := false
		for _, v := range list {
			if v == w {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestQueueWorkerCRSpec(t *testing.T) {
	zero, max := 0, 8
	app := &models.App{
		ID: "app-1", Name: "orders", Namespace: "orders", Image: "busybox", Kind: models.AppKindQueueWorker,
		Configuration: models.Configuration{Autoscaling: models.Autoscaling{Enabled: true, Min: 1, Max: 3}},
		Workload:      &models.Workload{Queue: &models.QueueTrigger{Type: "rabbitmq", Name: "orders", ConnectionEnvKey: "AMQP_URL", TargetPerInstance: 25, MinInstances: &zero, MaxInstances: max}},
	}
	schema := appToCRSpec(app, &config.Config{}, "")["schema"].(map[string]interface{})
	spec := schema["app"].(map[string]interface{})
	if spec["type"] != "worker" {
		t.Fatalf("type %v", spec["type"])
	}
	if _, ok := spec["autoscaling"]; ok {
		t.Error("KEDA owns the instance count, so no HPA settings")
	}
	raw, err := json.Marshal(spec["scaledObject"])
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{`"enabled":true`, `"minReplicaCount":0`, `"maxReplicaCount":8`, `"type":"rabbitmq"`, `"queueName":"orders"`, `"mode":"QueueLength"`, `"value":"25"`, `"parameter":"host"`, `"name":"orders-env"`, `"key":"AMQP_URL"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if _, ok := schema["resources"]; ok {
		t.Error("with no port, the worker type's own resources apply")
	}

	app.Configuration.Port = 8080
	schema = appToCRSpec(app, &config.Config{}, "")["schema"].(map[string]interface{})
	include, _ := schema["resources"].(map[string]interface{})["include"].([]string)
	if !strings.Contains(strings.Join(include, ","), "scaledobject") {
		t.Errorf("with a port, the explicit list must keep the scaled object: %v", include)
	}
}

func TestRedisQueueWorkerCRSpec(t *testing.T) {
	zero := 0
	app := &models.App{
		ID: "app-1", Name: "orders", Namespace: "orders", Image: "busybox", Kind: models.AppKindQueueWorker,
		Workload: &models.Workload{Queue: &models.QueueTrigger{Type: "redis", Name: "jobs", ConnectionEnvKey: "REDIS_ADDRESS", PasswordEnvKey: "REDIS_PASSWORD",
			TLS: true, Database: 2, TargetPerInstance: 25, MinInstances: &zero, MaxInstances: 4}},
	}
	schema := appToCRSpec(app, &config.Config{}, "")["schema"].(map[string]interface{})
	raw, err := json.Marshal(schema["app"].(map[string]interface{})["scaledObject"])
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	// Names from KEDA 2.16.1's redis_scaler.go, the version app-controller installs.
	for _, want := range []string{`"type":"redis"`, `"listName":"jobs"`, `"listLength":"25"`, `"enableTLS":"true"`, `"databaseIndex":"2"`,
		`"parameter":"address"`, `"key":"REDIS_ADDRESS"`, `"parameter":"password"`, `"key":"REDIS_PASSWORD"`, `"name":"orders-env"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, leak := range []string{"queueName", `"mode"`, `"protocol"`} {
		if strings.Contains(got, leak) {
			t.Errorf("RabbitMQ's %s in %s", leak, got)
		}
	}

	app.Workload.Queue.PasswordEnvKey, app.Workload.Queue.TLS, app.Workload.Queue.Database = "", false, 0
	raw, _ = json.Marshal(appToCRSpec(app, &config.Config{}, "")["schema"].(map[string]interface{})["app"].(map[string]interface{})["scaledObject"])
	for _, gone := range []string{"password", "enableTLS", "databaseIndex"} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("%s set when it wasn't asked for: %s", gone, raw)
		}
	}
}

func managedQueueApp() *models.App {
	return &models.App{
		ID: "app-q", Name: "queue", Namespace: "queue", Image: models.ManagedQueueImage, Kind: models.AppKindManagedQueue,
		Configuration: models.Configuration{
			Port:      models.ManagedQueuePort,
			Resources: models.Resources{Requests: models.ResourceSpec{CPU: "100m", Memory: "512Mi"}, Limits: models.ResourceSpec{CPU: "1", Memory: "1Gi"}},
			EnvVars: []models.EnvVar{
				{Key: "RABBITMQ_DEFAULT_USER", Value: "app"},
				{Key: "RABBITMQ_DEFAULT_PASS", IsSecret: true, Sealed: "AgPASS"},
				{Key: "RABBITMQ_URL", IsSecret: true, Sealed: "AgURL"},
			},
		},
	}
}

func TestManagedQueueCRSpec(t *testing.T) {
	spec := appToCRSpec(managedQueueApp(), &config.Config{}, "")
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if dump := os.Getenv("DUMP_MANAGED_QUEUE_SCHEMA"); dump != "" {
		schema, _ := json.Marshal(spec["schema"])
		if err := os.WriteFile(dump, schema, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{`"type":"stateful"`, `"volumeClaimTemplates"`, `"storage":"5Gi"`, `"mountPath":"/var/lib/rabbitmq"`, `"fsGroup":999`,
		`"cluster-autoscaler.kubernetes.io/safe-to-evict":"false"`, `"kubeopera.io/env-revision"`, `"containerPort":5672`,
		`chmod 600 /var/lib/rabbitmq/.erlang.cookie`, `exec docker-entrypoint.sh rabbitmq-server`} {
		if want == `"kubeopera.io/env-revision"` {
			want = envSecretRevisionAnnotation
		}
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "AgPASS") || strings.Contains(got, "AgURL") {
		t.Errorf("sealed values belong in the Secret: %s", got)
	}
	if strings.Contains(got, `"ingress":{"enabled":true`) {
		t.Errorf("a queue has no public address: %s", got)
	}
}

func TestMapStatefulSetToApp(t *testing.T) {
	one := int32(1)
	set := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: &one}}
	if a := mapStatefulSetToApp(set); a.Status != models.AppStatusDeploying || a.Health != models.HealthUnhealthy || a.Replicas.Desired != 1 {
		t.Errorf("starting: %+v", a)
	}
	set.Status.ReadyReplicas = 1
	if a := mapStatefulSetToApp(set); a.Status != models.AppStatusRunning || a.Health != models.HealthHealthy {
		t.Errorf("up: %+v", a)
	}
}
