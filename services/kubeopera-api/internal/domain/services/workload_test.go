package services

import (
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func intp(v int) *int { return &v }

func TestPrepareWorkloadFillsBatchDefaults(t *testing.T) {
	w, err := PrepareWorkload(models.AppKindCron, &models.Workload{Schedule: "0 2 * * *", TimeZone: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	if w.ConcurrencyPolicy != models.ConcurrencyForbid || *w.Retries != 2 || *w.TimeoutSeconds != 3600 ||
		*w.KeepSucceeded != 3 || *w.KeepFailed != 5 || *w.TTLSeconds != 86400 {
		t.Fatalf("defaults not applied: %+v", w)
	}
	if w.GracefulShutdownSeconds != nil {
		t.Fatal("worker default applied to a cron job")
	}

	w, err = PrepareWorkload(models.AppKindJob, nil)
	if err != nil || w == nil || *w.Retries != 2 {
		t.Fatalf("on-demand job with no workload: %+v %v", w, err)
	}
}

func TestPrepareWorkloadFillsWorkerDefaults(t *testing.T) {
	w, err := PrepareWorkload(models.AppKindWorker, nil)
	if err != nil || *w.GracefulShutdownSeconds != 30 || w.Retries != nil {
		t.Fatalf("worker defaults: %+v %v", w, err)
	}
}

func TestPrepareWorkloadRejects(t *testing.T) {
	cases := []struct {
		name string
		kind models.AppKind
		w    *models.Workload
		want string
	}{
		{"web with workload", models.AppKindWeb, &models.Workload{}, "only for background services"},
		{"cron without schedule", models.AppKindCron, &models.Workload{}, "schedule is required"},
		{"bad schedule", models.AppKindCron, &models.Workload{Schedule: "every day"}, "invalid schedule"},
		{"six fields", models.AppKindCron, &models.Workload{Schedule: "0 0 2 * * *"}, "invalid schedule"},
		{"tz in schedule", models.AppKindCron, &models.Workload{Schedule: "CRON_TZ=UTC 0 2 * * *"}, "time_zone"},
		{"bad zone", models.AppKindCron, &models.Workload{Schedule: "@daily", TimeZone: "Mars/Olympus"}, "unknown time zone"},
		{"local zone", models.AppKindCron, &models.Workload{Schedule: "@daily", TimeZone: "Local"}, "unknown time zone"},
		{"bad concurrency", models.AppKindJob, &models.Workload{ConcurrencyPolicy: "Queue"}, "concurrency policy"},
		{"zero timeout", models.AppKindJob, &models.Workload{TimeoutSeconds: intp(0)}, "timeout"},
		{"too many retries", models.AppKindJobOnDeploy, &models.Workload{Retries: intp(11)}, "retries"},
		{"health check on job", models.AppKindJob, &models.Workload{HealthCheck: &models.WorkloadHealthCheck{Type: "tcp", Port: 80}}, "only for workers"},
		{"exec without command", models.AppKindWorker, &models.Workload{HealthCheck: &models.WorkloadHealthCheck{Type: "exec"}}, "needs a command"},
		{"tcp without port", models.AppKindWorker, &models.Workload{HealthCheck: &models.WorkloadHealthCheck{Type: "tcp"}}, "needs a port"},
		{"negative shutdown", models.AppKindWorker, &models.Workload{GracefulShutdownSeconds: intp(-1)}, "graceful shutdown"},
	}
	for _, c := range cases {
		_, err := PrepareWorkload(c.kind, c.w)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", c.name, err, c.want)
		}
	}
}

func TestPrepareWorkloadWebWithoutWorkload(t *testing.T) {
	w, err := PrepareWorkload(models.AppKindWeb, nil)
	if err != nil || w != nil {
		t.Fatalf("web: %+v %v", w, err)
	}
}

func TestRunsInHours(t *testing.T) {
	// A Sunday, so "every Monday" lands 5 times in 730 hours (30.4 days)
	// starting from 2 November 2026.
	after := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		schedule, zone string
		want           int
	}{
		{"0 2 * * *", "", 30},
		{"0 * * * *", "", 730},
		{"*/5 * * * *", "UTC", 8760},
		{"0 2 * * 1", "Europe/London", 5},
		{"0 0 31 2 *", "", 0},
	}
	for _, c := range cases {
		got, err := RunsInHours(c.schedule, c.zone, 730, after)
		if err != nil {
			t.Fatalf("%s: %v", c.schedule, err)
		}
		if got != c.want {
			t.Errorf("%s: %d runs, want %d", c.schedule, got, c.want)
		}
	}
	if _, err := RunsInHours("daily", "", 730, after); err == nil {
		t.Error("a bad schedule should be refused")
	}
	if _, err := RunsInHours("0 2 * * *", "Mars/Base", 730, after); err == nil {
		t.Error("a bad zone should be refused")
	}
}

func queueWorkload(mutate func(*models.QueueTrigger)) *models.Workload {
	q := &models.QueueTrigger{Type: "rabbitmq", Name: "orders", ConnectionEnvKey: "AMQP_URL"}
	if mutate != nil {
		mutate(q)
	}
	return &models.Workload{Queue: q}
}

func TestPrepareQueueWorkerFillsDefaults(t *testing.T) {
	w, err := PrepareWorkload(models.AppKindQueueWorker, queueWorkload(nil))
	if err != nil {
		t.Fatal(err)
	}
	q := w.Queue
	if q.TargetPerInstance != 20 || *q.MinInstances != 0 || q.MaxInstances != 5 || *w.GracefulShutdownSeconds != 30 {
		t.Fatalf("defaults: %+v", q)
	}
}

func TestPrepareQueueWorkerRejects(t *testing.T) {
	bad := map[string]*models.Workload{
		"no queue":                        {},
		"other broker":                    queueWorkload(func(q *models.QueueTrigger) { q.Type = "kafka" }),
		"rabbit with a password variable": queueWorkload(func(q *models.QueueTrigger) { q.PasswordEnvKey = "P" }),
		"redis db too high":               queueWorkload(func(q *models.QueueTrigger) { q.Type = "redis"; q.Database = 16 }),
		"no name":                         queueWorkload(func(q *models.QueueTrigger) { q.Name = " " }),
		"no connection":                   queueWorkload(func(q *models.QueueTrigger) { q.ConnectionEnvKey = "" }),
		"bad target":                      queueWorkload(func(q *models.QueueTrigger) { q.TargetPerInstance = -1 }),
		"min over max":                    queueWorkload(func(q *models.QueueTrigger) { q.MinInstances = intp(6); q.MaxInstances = 5 }),
		"too many":                        queueWorkload(func(q *models.QueueTrigger) { q.MaxInstances = 51 }),
	}
	for name, w := range bad {
		if _, err := PrepareWorkload(models.AppKindQueueWorker, w); err == nil {
			t.Errorf("%s: should be refused", name)
		}
	}
	if _, err := PrepareWorkload(models.AppKindWorker, queueWorkload(nil)); err == nil {
		t.Error("a plain worker can't carry queue settings")
	}
}

func TestCheckQueueConnection(t *testing.T) {
	app := func(vars ...models.EnvVar) *models.App {
		return &models.App{Kind: models.AppKindQueueWorker, Workload: queueWorkload(nil), Configuration: models.Configuration{EnvVars: vars}}
	}
	if err := checkQueueConnection(app(models.EnvVar{Key: "AMQP_URL", IsSecret: true, Sealed: "AgX"})); err != nil {
		t.Fatal(err)
	}
	if err := checkQueueConnection(app(models.EnvVar{Key: "AMQP_URL", Value: "amqp://x"})); err == nil {
		t.Error("a plain variable isn't in the env Secret")
	}
	if err := checkQueueConnection(app()); err == nil {
		t.Error("a missing variable should be refused")
	}
	if err := checkQueueConnection(&models.App{Kind: models.AppKindWorker}); err != nil {
		t.Errorf("not a queue worker: %v", err)
	}
}

func TestPrepareRedisQueueWorker(t *testing.T) {
	w, err := PrepareWorkload(models.AppKindQueueWorker, queueWorkload(func(q *models.QueueTrigger) {
		q.Type, q.PasswordEnvKey, q.TLS, q.Database = "redis", "REDIS_PASSWORD", true, 3
	}))
	if err != nil {
		t.Fatal(err)
	}
	if w.Queue.TargetPerInstance != 20 {
		t.Fatalf("defaults: %+v", w.Queue)
	}
}

func TestCheckQueueConnectionChecksThePasswordToo(t *testing.T) {
	sealed := models.EnvVar{Key: "AMQP_URL", IsSecret: true, Sealed: "AgX"}
	app := &models.App{Kind: models.AppKindQueueWorker, Workload: queueWorkload(func(q *models.QueueTrigger) { q.PasswordEnvKey = "PW" }),
		Configuration: models.Configuration{EnvVars: []models.EnvVar{sealed}}}
	if err := checkQueueConnection(app); err == nil {
		t.Fatal("a missing password variable should be refused")
	}
	app.Configuration.EnvVars = append(app.Configuration.EnvVars, models.EnvVar{Key: "PW", Value: "plain"})
	if err := checkQueueConnection(app); err == nil {
		t.Fatal("a plain password variable should be refused")
	}
	app.Configuration.EnvVars[1].Sealed = "AgY"
	if err := checkQueueConnection(app); err != nil {
		t.Fatal(err)
	}
}
