package models

import "time"

// RunStatus is where one run of a job has got to.
type RunStatus string

const (
	RunRunning   RunStatus = "running"
	RunSucceeded RunStatus = "succeeded"
	RunFailed    RunStatus = "failed"
	RunCancelled RunStatus = "cancelled"
)

// RunTrigger is what started a run.
type RunTrigger string

const (
	TriggerSchedule RunTrigger = "schedule"
	TriggerManual   RunTrigger = "manual"
	TriggerDeploy   RunTrigger = "deploy"
)

// Why a run ended, beyond its status. Kubernetes supplies the others, such
// as BackoffLimitExceeded and DeadlineExceeded.
const (
	RunReasonOOMKilled = "OOMKilled"
	RunReasonCancelled = "Cancelled"
	// RunReasonRemoved is a run whose Job disappeared before it finished,
	// e.g. replaced by the next scheduled run.
	RunReasonRemoved = "JobRemoved"
)

// AppRun is one run of a cron, on-demand or run-after-deploy job.
type AppRun struct {
	ID          string     `json:"id"`
	AppID       string     `json:"app_id"`
	TenantID    string     `json:"-"`
	JobName     string     `json:"job_name"`
	Trigger     RunTrigger `json:"trigger"`
	TriggeredBy string     `json:"triggered_by,omitempty"`
	Status      RunStatus  `json:"status"`
	StartedAt   time.Time  `json:"started_at"`
	// RunningAt is when the first pod actually started; until then the run is
	// waiting, for example for a node. Nil means it hasn't, or never did.
	RunningAt  *time.Time `json:"running_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMS *int64     `json:"duration_ms,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Attempts   int        `json:"attempts"`
	Revision   string     `json:"revision,omitempty"`
}

// Finish marks the run as ended at the given time.
func (r *AppRun) Finish(status RunStatus, reason string, at time.Time) {
	r.Status, r.Reason, r.FinishedAt = status, reason, &at
	from := r.StartedAt
	if r.RunningAt != nil {
		from = *r.RunningAt
	}
	ms := at.Sub(from).Milliseconds()
	r.DurationMS = &ms
}
