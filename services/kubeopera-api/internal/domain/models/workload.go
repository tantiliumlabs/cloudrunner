package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// AppKind is what an app runs as. "web" is every app created before kinds
// existed (and any request that doesn't name one): a Deployment behind a
// Service and an Ingress. The others are background services: they have no
// public address.
type AppKind string

const (
	AppKindWeb AppKind = "web"
	// AppKindWorker is an always-on Deployment with no Service or Ingress
	// (a ClusterIP Service only when it sets a port).
	AppKindWorker AppKind = "worker"
	// AppKindQueueWorker is a worker whose instance count follows a queue's
	// depth, down to zero if allowed.
	AppKindQueueWorker AppKind = "queue-worker"
	// AppKindManagedQueue is a RabbitMQ broker the platform runs for the
	// environment: one instance with a persistent disk, no high availability.
	AppKindManagedQueue AppKind = "managed-queue"
	// AppKindCron is a CronJob on the workload's schedule.
	AppKindCron AppKind = "cron"
	// AppKindJob is a CronJob that never fires on its own (always
	// suspended): its template lives in git and runs are started on
	// demand from it.
	AppKindJob AppKind = "job"
	// AppKindJobOnDeploy is a Job that runs once for each release, e.g.
	// database migrations.
	AppKindJobOnDeploy AppKind = "job-on-deploy"
)

// ParseAppKind returns the kind for a request value; empty means web.
func ParseAppKind(s string) (AppKind, bool) {
	switch k := AppKind(s); k {
	case "":
		return AppKindWeb, true
	case AppKindWeb, AppKindWorker, AppKindQueueWorker, AppKindManagedQueue, AppKindCron, AppKindJob, AppKindJobOnDeploy:
		return k, true
	}
	return "", false
}

// IsBatch reports whether the kind runs to completion (a Job or CronJob)
// rather than staying up (a Deployment).
func (k AppKind) IsBatch() bool {
	return k == AppKindCron || k == AppKindJob || k == AppKindJobOnDeploy
}

// EffectiveKind is the app's kind, treating rows from before kinds existed
// as web.
func (a *App) EffectiveKind() AppKind {
	if a.Kind == "" {
		return AppKindWeb
	}
	return a.Kind
}

// Workload holds what a background service needs beyond Configuration:
// how it starts, when it runs and how long it may take. Pointer fields are
// nil until ApplyWorkloadDefaults fills them, so a stored workload always
// says exactly what the manifest runs.
type Workload struct {
	// Command and Args override the image's entrypoint and arguments.
	Command []string `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`

	// Cron only: a standard 5-field schedule and the IANA time zone it is
	// read in (empty means UTC).
	Schedule string `json:"schedule,omitempty"`
	TimeZone string `json:"time_zone,omitempty"`
	// ConcurrencyPolicy is Forbid, Replace or Allow: what happens when a
	// run is due while the previous one is still going.
	ConcurrencyPolicy string `json:"concurrency_policy,omitempty"`
	// Suspended pauses a cron schedule. It is changed through the CR (git),
	// never on the live CronJob, which Flux would revert.
	Suspended bool `json:"suspended,omitempty"`

	// Jobs: retries after a failed attempt, and the wall-clock limit for a
	// whole run.
	Retries        *int `json:"retries,omitempty"`
	TimeoutSeconds *int `json:"timeout_seconds,omitempty"`
	// Finished runs kept by Kubernetes, and how long a finished run's pods
	// (and so its logs) are kept.
	KeepSucceeded *int `json:"keep_succeeded,omitempty"`
	KeepFailed    *int `json:"keep_failed,omitempty"`
	TTLSeconds    *int `json:"ttl_seconds,omitempty"`
	Parallelism   *int `json:"parallelism,omitempty"`
	Completions   *int `json:"completions,omitempty"`

	// SourceAppID names the app in the same environment whose image this
	// service was created from. KeepInStep (on unless turned off) also moves
	// it to each new image of that app. Most workers share their web app's
	// image and differ only in Command.
	SourceAppID string `json:"source_app_id,omitempty"`
	KeepInStep  *bool  `json:"keep_in_step,omitempty"`

	// Queue workers: the queue it scales with.
	Queue *QueueTrigger `json:"queue,omitempty"`

	// Workers: how long a pod gets to finish its current work on shutdown.
	GracefulShutdownSeconds *int `json:"graceful_shutdown_seconds,omitempty"`
	// Workers: how liveness is checked without an HTTP endpoint.
	HealthCheck *WorkloadHealthCheck `json:"health_check,omitempty"`
}

// QueueTrigger is the queue a queue worker's instance count follows.
type QueueTrigger struct {
	// Type is the broker: rabbitmq or redis.
	Type string `json:"type"`
	// Name is the queue, or for Redis the list.
	Name string `json:"name"`
	// ConnectionEnvKey names the app's secret variable the autoscaler connects
	// with: for RabbitMQ the connection URL, for Redis host:port. It reads it
	// from the app's env Secret, so it never appears in a manifest.
	ConnectionEnvKey string `json:"connection_env_key"`
	// ManagedQueueID names a managed queue in the same environment to use
	// instead of bringing a broker. The connection is then filled in for you.
	ManagedQueueID string `json:"managed_queue_id,omitempty"`
	// Redis only: the secret variable holding the password, if there is one,
	// whether to connect with TLS, and which database the list is in.
	PasswordEnvKey string `json:"password_env_key,omitempty"`
	TLS            bool   `json:"tls,omitempty"`
	Database       int    `json:"database,omitempty"`
	// TargetPerInstance is how many waiting messages one instance is meant
	// to keep up with.
	TargetPerInstance int  `json:"target_per_instance,omitempty"`
	MinInstances      *int `json:"min_instances,omitempty"`
	MaxInstances      int  `json:"max_instances,omitempty"`
}

// What every managed queue runs: pinned so that a restart can't change it, and
// a fixed size until there's a reason to offer others.
const (
	ManagedQueueImage    = "rabbitmq:3.13-alpine"
	ManagedQueuePort     = 5672
	ManagedQueueDiskGB   = 5
	ManagedQueueUser     = "app"
	ManagedQueueURLKey   = "RABBITMQ_URL"
	managedQueuePassKey  = "RABBITMQ_DEFAULT_PASS"
	managedQueueUserKey  = "RABBITMQ_DEFAULT_USER"
	managedQueueNodeKey  = "RABBITMQ_NODENAME"
	managedQueueNodeName = "rabbit@localhost"
)

// ManagedQueueEnvVars is a managed queue's configuration. The URL is stored too,
// so services using the queue can be given it without anything keeping the
// password in plain text.
func ManagedQueueEnvVars(appName, password string) []EnvVar {
	return []EnvVar{
		{Key: managedQueueUserKey, Value: ManagedQueueUser},
		{Key: managedQueueNodeKey, Value: managedQueueNodeName},
		{Key: managedQueuePassKey, Value: password, IsSecret: true},
		{Key: ManagedQueueURLKey, Value: fmt.Sprintf("amqp://%s:%s@%s.%s.svc:%d/", ManagedQueueUser, password, appName, appName, ManagedQueuePort), IsSecret: true},
	}
}

const (
	QueueTypeRabbitMQ = "rabbitmq"
	QueueTypeRedis    = "redis"
)

type WorkloadHealthCheck struct {
	Type    string   `json:"type"` // none | exec | tcp
	Command []string `json:"command,omitempty"`
	Port    int      `json:"port,omitempty"`
}

const (
	ConcurrencyForbid  = "Forbid"
	ConcurrencyReplace = "Replace"
	ConcurrencyAllow   = "Allow"
)

// Workload defaults, applied at creation so the stored workload and the
// manifest agree.
const (
	DefaultJobRetries          = 2
	DefaultJobTimeoutSeconds   = 3600
	DefaultKeepSucceeded       = 3
	DefaultKeepFailed          = 5
	DefaultJobTTLSeconds       = 86400
	DefaultGracefulShutdownSec = 30
	DefaultQueueTarget         = 20
	DefaultQueueMaxInstances   = 5
)

func intPtr(v int) *int { return &v }

// FollowsImage reports whether the app moves to each new image of its source
// app, rather than having its own image set.
func (a *App) FollowsImage() bool {
	return a.Workload != nil && a.Workload.SourceAppID != "" &&
		(a.Workload.KeepInStep == nil || *a.Workload.KeepInStep)
}

// WorkloadRevision fingerprints what a run actually executes: image,
// command, arguments, env and resources. A job-on-deploy Job's pods carry
// it, so a Job built from an older spec can be told apart from the current
// one. Flux applies changes minutes after they reach git, and until then
// the old Job's result says nothing about the release being deployed.
// Limits such as retries are left out so changing them isn't a new release.
func WorkloadRevision(app *App) string {
	type envVar struct{ Key, Value, Sealed string }
	in := struct {
		Image     string
		Command   []string
		Args      []string
		Env       []envVar
		Resources Resources
	}{Image: app.Image, Resources: app.Configuration.Resources}
	if app.Workload != nil {
		in.Command, in.Args = app.Workload.Command, app.Workload.Args
	}
	for _, e := range app.Configuration.EnvVars {
		in.Env = append(in.Env, envVar{e.Key, e.Value, e.Sealed})
	}
	// Marshalling these field types can't fail.
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

// ApplyWorkloadDefaults fills every unset field the kind uses. It returns
// the workload it filled (a new one when w is nil), or nil for web.
func ApplyWorkloadDefaults(kind AppKind, w *Workload) *Workload {
	if kind == AppKindWeb {
		return nil
	}
	if w == nil {
		w = &Workload{}
	}
	if w.SourceAppID != "" && w.KeepInStep == nil {
		keep := true
		w.KeepInStep = &keep
	}
	if kind.IsBatch() {
		if w.ConcurrencyPolicy == "" {
			w.ConcurrencyPolicy = ConcurrencyForbid
		}
		if w.Retries == nil {
			w.Retries = intPtr(DefaultJobRetries)
		}
		if w.TimeoutSeconds == nil {
			w.TimeoutSeconds = intPtr(DefaultJobTimeoutSeconds)
		}
		if w.KeepSucceeded == nil {
			w.KeepSucceeded = intPtr(DefaultKeepSucceeded)
		}
		if w.KeepFailed == nil {
			w.KeepFailed = intPtr(DefaultKeepFailed)
		}
		if w.TTLSeconds == nil {
			w.TTLSeconds = intPtr(DefaultJobTTLSeconds)
		}
		return w
	}
	if w.GracefulShutdownSeconds == nil {
		w.GracefulShutdownSeconds = intPtr(DefaultGracefulShutdownSec)
	}
	if kind == AppKindQueueWorker && w.Queue != nil {
		if w.Queue.ManagedQueueID != "" {
			w.Queue.Type = QueueTypeRabbitMQ
			if w.Queue.ConnectionEnvKey == "" {
				w.Queue.ConnectionEnvKey = ManagedQueueURLKey
			}
		}
		if w.Queue.TargetPerInstance == 0 {
			w.Queue.TargetPerInstance = DefaultQueueTarget
		}
		if w.Queue.MinInstances == nil {
			w.Queue.MinInstances = intPtr(0)
		}
		if w.Queue.MaxInstances == 0 {
			w.Queue.MaxInstances = DefaultQueueMaxInstances
		}
	}
	return w
}
