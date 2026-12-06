package services

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// Limits on what a tenant can ask a background service for. Generous for
// now; per-plan limits are an open decision (see the background services
// plan).
const (
	maxJobTimeoutSeconds = 86400
	maxJobRetries        = 10
	maxKeptRuns          = 20
	maxJobTTLSeconds     = 7 * 86400
	maxJobParallelism    = 20
	maxGracefulShutdown  = 3600
	maxQueueInstances    = 50
	maxQueueTarget       = 100000
	maxRedisDatabase     = 15
)

// PrepareWorkload validates a background service's workload for its kind
// and fills its defaults, returning the workload to store. Web apps must
// not carry one.
func PrepareWorkload(kind models.AppKind, w *models.Workload) (*models.Workload, error) {
	if kind == models.AppKindWeb {
		if w != nil {
			return nil, pkgerrors.NewValidationError("workload settings are only for background services")
		}
		return nil, nil
	}
	w = models.ApplyWorkloadDefaults(kind, w)
	if err := validateWorkload(kind, w); err != nil {
		return nil, pkgerrors.NewValidationError(err.Error())
	}
	return w, nil
}

// Bounds on how many run times one preview returns.
const (
	defaultSchedulePreview = 5
	maxSchedulePreview     = 20
)

// SchedulePreview lists a schedule's next run times in its time zone, so the
// wizard shows what Kubernetes will do. An empty zone means UTC. Empty for a
// schedule that never fires.
func SchedulePreview(schedule, timeZone string, n int, after time.Time) ([]time.Time, error) {
	if err := validateSchedule(schedule); err != nil {
		return nil, pkgerrors.NewValidationError(err.Error())
	}
	if timeZone == "Local" {
		return nil, pkgerrors.NewValidationError(fmt.Sprintf("unknown time zone %q: use an IANA name such as Europe/London", timeZone))
	}
	loc, err := time.LoadLocation(timeZone)
	if err != nil {
		return nil, pkgerrors.NewValidationError(fmt.Sprintf("unknown time zone %q: use an IANA name such as Europe/London", timeZone))
	}
	if n <= 0 {
		n = defaultSchedulePreview
	}
	if n > maxSchedulePreview {
		n = maxSchedulePreview
	}
	parsed, err := cron.ParseStandard(schedule)
	if err != nil {
		return nil, pkgerrors.NewValidationError(err.Error())
	}
	times := make([]time.Time, 0, n)
	at := after.In(loc)
	for len(times) < n {
		at = parsed.Next(at)
		if at.IsZero() {
			break
		}
		times = append(times, at)
	}
	return times, nil
}

// RunsInHours counts how many times a schedule fires in the given hours after
// a moment, for pricing a scheduled job. It counts what will happen rather than
// assuming a 30-day month, so "every Monday" is 4 or 5.
func RunsInHours(schedule, timeZone string, hours int, after time.Time) (int, error) {
	if err := validateSchedule(schedule); err != nil {
		return 0, pkgerrors.NewValidationError(err.Error())
	}
	loc, err := time.LoadLocation(timeZone)
	if err != nil || timeZone == "Local" {
		return 0, pkgerrors.NewValidationError(fmt.Sprintf("unknown time zone %q: use an IANA name such as Europe/London", timeZone))
	}
	parsed, err := cron.ParseStandard(schedule)
	if err != nil {
		return 0, pkgerrors.NewValidationError(err.Error())
	}
	at := after.In(loc)
	end := at.Add(time.Duration(hours) * time.Hour)
	runs := 0
	for {
		at = parsed.Next(at)
		if at.IsZero() || at.After(end) {
			return runs, nil
		}
		runs++
	}
}

func validateQueue(q *models.QueueTrigger) error {
	if q == nil {
		return fmt.Errorf("a queue worker needs a queue")
	}
	switch q.Type {
	case models.QueueTypeRedis:
		if q.Database < 0 || q.Database > maxRedisDatabase {
			return fmt.Errorf("the Redis database must be between 0 and %d", maxRedisDatabase)
		}
	case models.QueueTypeRabbitMQ:
		if q.PasswordEnvKey != "" || q.TLS || q.Database != 0 {
			return fmt.Errorf("for RabbitMQ, put the password, TLS and virtual host in the connection URL")
		}
	default:
		return fmt.Errorf("the queue type must be %s or %s", models.QueueTypeRabbitMQ, models.QueueTypeRedis)
	}
	if strings.TrimSpace(q.Name) == "" {
		return fmt.Errorf("which queue should it scale with?")
	}
	if q.ManagedQueueID != "" && q.Type != models.QueueTypeRabbitMQ {
		return fmt.Errorf("a managed queue is RabbitMQ")
	}
	if q.ConnectionEnvKey == "" {
		return fmt.Errorf("a queue worker needs the secret variable holding the broker's connection URL")
	}
	if q.TargetPerInstance < 1 || q.TargetPerInstance > maxQueueTarget {
		return fmt.Errorf("messages per instance must be between 1 and %d", maxQueueTarget)
	}
	if *q.MinInstances < 0 || q.MaxInstances < 1 || *q.MinInstances > q.MaxInstances || q.MaxInstances > maxQueueInstances {
		return fmt.Errorf("instances must satisfy 0 <= fewest <= most <= %d, with at least 1 at most", maxQueueInstances)
	}
	return nil
}

// checkQueueConnection runs once secrets are prepared: the autoscaler reads the
// connection from the app's env Secret, so it has to be stored there.
func checkQueueConnection(app *models.App) error {
	if app.EffectiveKind() != models.AppKindQueueWorker || app.Workload == nil || app.Workload.Queue == nil {
		return nil
	}
	keys := []string{app.Workload.Queue.ConnectionEnvKey}
	if app.Workload.Queue.PasswordEnvKey != "" {
		keys = append(keys, app.Workload.Queue.PasswordEnvKey)
	}
	for _, key := range keys {
		if err := checkSealedVariable(app, key); err != nil {
			return err
		}
	}
	return nil
}

func checkSealedVariable(app *models.App, key string) error {
	for _, e := range app.Configuration.EnvVars {
		if e.Key == key {
			if e.Sealed == "" {
				return pkgerrors.NewValidationError(key + " must be a secret variable: the autoscaler reads the connection from your secrets")
			}
			return nil
		}
	}
	return pkgerrors.NewValidationError("the queue connection variable " + key + " isn't one of this service's variables")
}

func validateWorkload(kind models.AppKind, w *models.Workload) error {
	if kind == models.AppKindQueueWorker {
		if err := validateQueue(w.Queue); err != nil {
			return err
		}
	} else if w.Queue != nil {
		return fmt.Errorf("queue settings are only for queue workers")
	}
	if w.KeepInStep != nil && w.SourceAppID == "" {
		return fmt.Errorf("keep_in_step needs source_app_id: the app to keep in step with")
	}
	if kind == models.AppKindCron {
		if err := validateSchedule(w.Schedule); err != nil {
			return err
		}
	}
	if w.TimeZone != "" {
		if _, err := time.LoadLocation(w.TimeZone); err != nil || w.TimeZone == "Local" {
			return fmt.Errorf("unknown time zone %q: use an IANA name such as Europe/London", w.TimeZone)
		}
	}
	if !kind.IsBatch() {
		if w.GracefulShutdownSeconds != nil && (*w.GracefulShutdownSeconds < 0 || *w.GracefulShutdownSeconds > maxGracefulShutdown) {
			return fmt.Errorf("graceful shutdown must be between 0 and %d seconds", maxGracefulShutdown)
		}
		return validateHealthCheck(w.HealthCheck)
	}
	switch w.ConcurrencyPolicy {
	case models.ConcurrencyForbid, models.ConcurrencyReplace, models.ConcurrencyAllow:
	default:
		return fmt.Errorf("concurrency policy must be Forbid, Replace or Allow")
	}
	checks := []struct {
		name     string
		v        *int
		min, max int
	}{
		{"timeout", w.TimeoutSeconds, 1, maxJobTimeoutSeconds},
		{"retries", w.Retries, 0, maxJobRetries},
		{"succeeded runs kept", w.KeepSucceeded, 0, maxKeptRuns},
		{"failed runs kept", w.KeepFailed, 0, maxKeptRuns},
		{"log retention", w.TTLSeconds, 0, maxJobTTLSeconds},
		{"parallelism", w.Parallelism, 1, maxJobParallelism},
		{"completions", w.Completions, 1, maxJobParallelism},
	}
	for _, c := range checks {
		if c.v != nil && (*c.v < c.min || *c.v > c.max) {
			return fmt.Errorf("%s must be between %d and %d", c.name, c.min, c.max)
		}
	}
	if w.HealthCheck != nil {
		return fmt.Errorf("health checks are only for workers")
	}
	return nil
}

// validateSchedule accepts the 5-field cron expressions a Kubernetes
// CronJob accepts (the same parser), minus CRON_TZ/TZ prefixes: the zone
// is set through time_zone instead.
func validateSchedule(schedule string) error {
	s := strings.TrimSpace(schedule)
	if s == "" {
		return fmt.Errorf("a schedule is required for a scheduled job")
	}
	if strings.HasPrefix(s, "CRON_TZ=") || strings.HasPrefix(s, "TZ=") {
		return fmt.Errorf("set the time zone with time_zone, not inside the schedule")
	}
	if _, err := cron.ParseStandard(s); err != nil {
		return fmt.Errorf("invalid schedule %q: %v", schedule, err)
	}
	return nil
}

func validateHealthCheck(h *models.WorkloadHealthCheck) error {
	if h == nil {
		return nil
	}
	switch h.Type {
	case "", "none":
	case "exec":
		if len(h.Command) == 0 {
			return fmt.Errorf("a command health check needs a command")
		}
	case "tcp":
		if h.Port < 1 || h.Port > 65535 {
			return fmt.Errorf("a TCP health check needs a port between 1 and 65535")
		}
	default:
		return fmt.Errorf("health check type must be none, exec or tcp")
	}
	return nil
}
