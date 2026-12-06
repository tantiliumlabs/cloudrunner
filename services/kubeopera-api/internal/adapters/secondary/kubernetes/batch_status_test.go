package kubernetes

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func cronJob(suspend bool, active int) *batchv1.CronJob {
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "report"}}
	cj.Spec.Suspend = &suspend
	for i := 0; i < active; i++ {
		cj.Status.Active = append(cj.Status.Active, corev1.ObjectReference{Name: "report-run"})
	}
	return cj
}

func finishedJob(failed bool, at time.Time) batchv1.Job {
	j := batchv1.Job{}
	t := metav1.NewTime(at)
	if failed {
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: t}}
	} else {
		j.Status.CompletionTime = &t
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	}
	return j
}

func TestCronJobStatus(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		cj     *batchv1.CronJob
		jobs   []batchv1.Job
		status models.AppStatus
		health models.HealthStatus
	}{
		{"no runs yet", cronJob(false, 0), nil, models.AppStatusScheduled, models.HealthHealthy},
		{"paused", cronJob(true, 0), nil, models.AppStatusPaused, models.HealthHealthy},
		{"running beats paused", cronJob(true, 1), nil, models.AppStatusRunning, models.HealthHealthy},
		{"last run failed", cronJob(false, 0), []batchv1.Job{finishedJob(false, now.Add(-time.Hour)), finishedJob(true, now)}, models.AppStatusScheduled, models.HealthUnhealthy},
		{"recovered after a failure", cronJob(false, 0), []batchv1.Job{finishedJob(true, now.Add(-time.Hour)), finishedJob(false, now)}, models.AppStatusScheduled, models.HealthHealthy},
		{"unfinished runs ignored", cronJob(false, 1), []batchv1.Job{{}, finishedJob(false, now)}, models.AppStatusRunning, models.HealthHealthy},
	}
	for _, c := range cases {
		got := mapCronJobToApp(c.cj, c.jobs)
		if got.Status != c.status || got.Health != c.health {
			t.Errorf("%s: got %s/%s, want %s/%s", c.name, got.Status, got.Health, c.status, c.health)
		}
	}
}

func TestJobStatus(t *testing.T) {
	now := time.Now()
	failed, done := finishedJob(true, now), finishedJob(false, now)
	running := batchv1.Job{Status: batchv1.JobStatus{Active: 1}}
	suspend := true
	cancelled := batchv1.Job{Spec: batchv1.JobSpec{Suspend: &suspend}}
	finishedThenSuspended := finishedJob(true, now)
	finishedThenSuspended.Spec.Suspend = &suspend
	for _, c := range []struct {
		job    batchv1.Job
		status models.AppStatus
		health models.HealthStatus
	}{
		{failed, models.AppStatusFailed, models.HealthUnhealthy},
		{done, models.AppStatusSucceeded, models.HealthHealthy},
		{running, models.AppStatusRunning, models.HealthHealthy},
		{cancelled, models.AppStatusCancelled, models.HealthHealthy},
		{finishedThenSuspended, models.AppStatusFailed, models.HealthUnhealthy},
	} {
		got := mapJobToApp(&c.job)
		if got.Status != c.status || got.Health != c.health {
			t.Errorf("got %s/%s, want %s/%s", got.Status, got.Health, c.status, c.health)
		}
	}
}

func TestLiveImageAndRevisionAreRead(t *testing.T) {
	podSpec := corev1.PodSpec{Containers: []corev1.Container{{Image: "busybox:2"}}}
	job := batchv1.Job{}
	job.Spec.Template.Spec = podSpec
	job.Spec.Template.Annotations = map[string]string{workloadRevisionAnnotation: "abc"}
	if got := mapJobToApp(&job); got.Image != "busybox:2" || got.LiveRevision != "abc" {
		t.Fatalf("job: %+v", got)
	}
	cj := cronJob(false, 0)
	cj.Spec.JobTemplate.Spec.Template.Spec = podSpec
	if got := mapCronJobToApp(cj, nil); got.Image != "busybox:2" {
		t.Fatalf("cron: %+v", got)
	}
}
