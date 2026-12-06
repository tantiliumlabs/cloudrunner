package generator

import (
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/schema"
)

func batchSpec(appType string) schema.Schema {
	suspend := true
	return schema.Schema{App: schema.AppSpec{
		Name: "report", Namespace: "report", Type: appType,
		Containers: []schema.ContainerSpec{{Name: "report", Image: "busybox:1.36", Command: []string{"sh", "-c", "echo hi"}}},
		CronJob:    schema.CronJobSpec{Schedule: "0 2 * * *", Suspend: &suspend},
	}}
}

func TestBatchPodsNeverRestartInPlace(t *testing.T) {
	for appType, file := range map[string]string{"job": "job.yaml", "cron": "cronjob.yaml"} {
		g := NewInMemory()
		if err := g.Generate(batchSpec(appType)); err != nil {
			t.Fatalf("%s: %v", appType, err)
		}
		out := string(g.Manifests()[file])
		if out == "" {
			t.Fatalf("%s: %s not generated", appType, file)
		}
		for _, want := range []string{"restartPolicy: Never", "app: report", "echo hi"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q in\n%s", appType, want, out)
			}
		}
		if appType == "cron" && !strings.Contains(out, "suspend: true") {
			t.Errorf("cron: suspend not rendered\n%s", out)
		}
	}
}

func TestLongRunningPodsKeepDefaultRestartPolicy(t *testing.T) {
	spec := batchSpec("worker")
	g := NewInMemory()
	if err := g.Generate(spec); err != nil {
		t.Fatal(err)
	}
	if out := string(g.Manifests()["deployment.yaml"]); strings.Contains(out, "restartPolicy") {
		t.Fatalf("worker Deployment got a restartPolicy:\n%s", out)
	}
}

func queueSpec() schema.Schema {
	zero := int32(0)
	cooldown := int32(120)
	return schema.Schema{App: schema.AppSpec{
		Name: "orders", Namespace: "orders", Type: "worker",
		Containers:  []schema.ContainerSpec{{Name: "orders", Image: "busybox"}},
		Autoscaling: schema.HPASpec{Enabled: true, MaxReplicas: 9},
		ScaledObject: schema.ScaledObjectSpec{
			Enabled: true, MinReplicaCount: &zero, MaxReplicaCount: 6, CooldownPeriod: &cooldown,
			Triggers: []schema.ScaleTrigger{{
				Type:     "rabbitmq",
				Metadata: map[string]string{"queueName": "orders", "mode": "QueueLength", "value": "20"},
				Secrets:  []schema.ScaleTriggerSecret{{Parameter: "host", Name: "orders-env", Key: "AMQP_URL"}},
			}},
		},
	}}
}

func TestScaledObjectRendering(t *testing.T) {
	g := NewInMemory()
	if err := g.Generate(queueSpec()); err != nil {
		t.Fatal(err)
	}
	m := g.Manifests()
	so := string(m["scaledobject.yaml"])
	for _, want := range []string{"kind: ScaledObject", "name: orders", "maxReplicaCount: 6", "minReplicaCount: 0", "cooldownPeriod: 120", "type: rabbitmq", "queueName: orders", "name: orders-trigger-0"} {
		if !strings.Contains(so, want) {
			t.Errorf("missing %q in\n%s", want, so)
		}
	}
	auth := string(m["triggerauthentication-0.yaml"])
	for _, want := range []string{"kind: TriggerAuthentication", "name: orders-trigger-0", "parameter: host", "name: orders-env", "key: AMQP_URL"} {
		if !strings.Contains(auth, want) {
			t.Errorf("missing %q in\n%s", want, auth)
		}
	}
	if _, ok := m["hpa.yaml"]; ok {
		t.Error("KEDA owns the HPA, so none should be rendered")
	}
	// Flux would put a replica count back on every reconcile.
	if strings.Contains(string(m["deployment.yaml"]), "replicas:") {
		t.Errorf("deployment sets replicas:\n%s", m["deployment.yaml"])
	}
}

func TestNoScaledObjectLeavesWorkerUnchanged(t *testing.T) {
	spec := queueSpec()
	spec.App.ScaledObject = schema.ScaledObjectSpec{}
	g := NewInMemory()
	if err := g.Generate(spec); err != nil {
		t.Fatal(err)
	}
	m := g.Manifests()
	if _, ok := m["scaledobject.yaml"]; ok {
		t.Error("scaled object rendered when off")
	}
	if _, ok := m["hpa.yaml"]; !ok {
		t.Error("HPA not rendered")
	}
	// The HPA owns the count here too: see TestHPALeavesReplicasToIt.
	if strings.Contains(string(m["deployment.yaml"]), "replicas:") {
		t.Error("replicas rendered with an HPA")
	}
}

func TestHPALeavesReplicasToIt(t *testing.T) {
	two := int32(2)
	spec := schema.Schema{App: schema.AppSpec{
		Name: "web", Namespace: "web", Type: "api", Replicas: &two,
		Containers:  []schema.ContainerSpec{{Name: "web", Image: "busybox"}},
		Autoscaling: schema.HPASpec{Enabled: true, MaxReplicas: 4},
	}}
	g := NewInMemory()
	if err := g.Generate(spec); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(g.Manifests()["deployment.yaml"]), "replicas:") {
		t.Errorf("Flux would fight the HPA:\n%s", g.Manifests()["deployment.yaml"])
	}
	spec.App.Autoscaling.Enabled = false
	g = NewInMemory()
	if err := g.Generate(spec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(g.Manifests()["deployment.yaml"]), "replicas: 2") {
		t.Errorf("replicas lost without an HPA:\n%s", g.Manifests()["deployment.yaml"])
	}
}
