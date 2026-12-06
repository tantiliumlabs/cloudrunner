package kubernetes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func terminatedPod(code int32, reason string, at time.Time) corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason, FinishedAt: metav1.NewTime(at)}},
	}}}}
}

func TestMapJobToRun(t *testing.T) {
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	end := start.Add(90 * time.Second)

	running := batchv1.Job{ObjectMeta: metav1.ObjectMeta{UID: "u1", Name: "r1", Labels: map[string]string{labelTrigger: "manual"}, Annotations: map[string]string{annotationTriggeredBy: "maya@acme.test"}}}
	running.Status.StartTime = &metav1.Time{Time: start}
	running.Status.Active = 1
	run := mapJobToRun(&running, nil)
	if run.ID != "u1" || run.Status != models.RunRunning || run.Trigger != models.TriggerManual || run.TriggeredBy != "maya@acme.test" || run.FinishedAt != nil || run.Attempts != 1 || !run.StartedAt.Equal(start) {
		t.Fatalf("running: %+v", run)
	}

	done := finishedJob(false, end)
	done.Status.StartTime = &metav1.Time{Time: start}
	done.Status.Succeeded = 1
	done.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(cronJob(false, 0), batchv1.SchemeGroupVersion.WithKind("CronJob"))}
	run = mapJobToRun(&done, []corev1.Pod{terminatedPod(0, "Completed", end)})
	if run.Status != models.RunSucceeded || run.Trigger != models.TriggerSchedule || *run.DurationMS != 90000 || *run.ExitCode != 0 || run.Reason != "" {
		t.Fatalf("succeeded: %+v", run)
	}

	failed := finishedJob(true, end)
	failed.Status.Conditions[0].Reason = "BackoffLimitExceeded"
	failed.Status.Failed = 3
	run = mapJobToRun(&failed, []corev1.Pod{terminatedPod(1, "Error", start), terminatedPod(137, "OOMKilled", end)})
	if run.Status != models.RunFailed || run.Trigger != models.TriggerDeploy || run.Reason != models.RunReasonOOMKilled || *run.ExitCode != 137 || run.Attempts != 3 {
		t.Fatalf("out of memory: %+v", run)
	}

	run = mapJobToRun(&failed, []corev1.Pod{terminatedPod(1, "Error", end)})
	if run.Reason != "BackoffLimitExceeded" || *run.ExitCode != 1 {
		t.Fatalf("backoff: %+v", run)
	}
}

func TestRunRevision(t *testing.T) {
	job := batchv1.Job{}
	job.Spec.Template.Spec.Containers = []corev1.Container{{Image: "busybox:1"}}
	if got := mapJobToRun(&job, nil).Revision; got != "busybox:1" {
		t.Fatalf("image: %q", got)
	}
	job.Spec.Template.Annotations = map[string]string{workloadRevisionAnnotation: "abc"}
	if got := mapJobToRun(&job, nil).Revision; got != "abc" {
		t.Fatalf("annotation: %q", got)
	}
}

func TestManualRunFromCronJob(t *testing.T) {
	cj := cronJob(true, 0)
	cj.UID = "cj-uid"
	cj.Spec.JobTemplate.Labels = map[string]string{"app": "report", labelAppID: "app-1"}
	job := jobFromCronJob(cj)
	app := &models.App{ID: "app-1", Name: "report", Namespace: "report", Kind: models.AppKindCron}
	prepareManualRun(job, app, "maya@acme.test")

	owner := metav1.GetControllerOf(job)
	if owner == nil || owner.Kind != "CronJob" || owner.UID != "cj-uid" {
		t.Fatalf("owner: %+v", owner)
	}
	if job.GenerateName != "report-run-" || job.Namespace != "report" || job.Name != "" {
		t.Fatalf("name: %+v", job.ObjectMeta)
	}
	if job.Labels["app"] != "report" || job.Labels[labelTrigger] != "manual" || job.Annotations[annotationTriggeredBy] != "maya@acme.test" || job.Annotations[annotationInstantiate] != "manual" {
		t.Fatalf("meta: %+v", job.ObjectMeta)
	}
	if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != int32(models.DefaultJobTTLSeconds) {
		t.Fatalf("ttl: %v", job.Spec.TTLSecondsAfterFinished)
	}
	// A manual label beats the owner when reading it back.
	if got := mapJobToRun(job, nil).Trigger; got != models.TriggerManual {
		t.Fatalf("trigger: %s", got)
	}
}

func TestManualRunFromJobGetsItsOwnPods(t *testing.T) {
	manual := true
	live := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "migrate", UID: "live", ResourceVersion: "9",
		Labels:      map[string]string{"app": "migrate", "job-name": "migrate", "controller-uid": "live"},
		Annotations: map[string]string{fluxForceAnnotation: "enabled"},
	}}
	live.Spec.ManualSelector = &manual
	live.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"batch.kubernetes.io/controller-uid": "live"}}
	live.Spec.Template.Labels = map[string]string{"app": "migrate", "batch.kubernetes.io/controller-uid": "live", "batch.kubernetes.io/job-name": "migrate", "job-name": "migrate", "controller-uid": "live"}
	live.Spec.Template.Annotations = map[string]string{workloadRevisionAnnotation: "abc"}

	job := jobFromJob(live)
	if job.UID != "" || job.ResourceVersion != "" || job.Name != "" || job.Spec.Selector != nil || job.Spec.ManualSelector != nil {
		t.Fatalf("kept the original's identity: %+v", job)
	}
	if _, ok := job.Annotations[fluxForceAnnotation]; ok {
		t.Fatal("copy kept the Flux annotation")
	}
	want := map[string]string{"app": "migrate"}
	if len(job.Spec.Template.Labels) != 1 || job.Spec.Template.Labels["app"] != want["app"] || len(job.Labels) != 1 {
		t.Fatalf("labels: %+v %+v", job.Labels, job.Spec.Template.Labels)
	}
	if job.Spec.Template.Annotations[workloadRevisionAnnotation] != "abc" {
		t.Fatal("copy lost its revision")
	}
	if live.Spec.Template.Labels["job-name"] != "migrate" {
		t.Fatal("changed the live Job")
	}
}

func TestManualRunNameFits(t *testing.T) {
	long := "a123456789a123456789a123456789a123456789a123456789a123456789abc"
	job := &batchv1.Job{}
	prepareManualRun(job, &models.App{Name: long, Namespace: "ns", Kind: models.AppKindJob}, "")
	if len(job.GenerateName) > maxRunNamePrefix {
		t.Fatalf("%d characters", len(job.GenerateName))
	}
	if _, ok := job.Annotations[annotationTriggeredBy]; ok {
		t.Fatal("empty triggered-by annotation")
	}
}

// The labels each kind of Job really has: only a Job with no labels of its own,
// which is what a CronJob spawns, inherits app=<name> from its pod template.
func TestListRunsFindsEveryKindOfJob(t *testing.T) {
	release := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migrate", UID: "u-release", Labels: map[string]string{"app.kubernetes.io/name": "migrate", labelAppID: "app-1", labelAppKind: "job-on-deploy"}}}
	scheduled := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migrate-123", UID: "u-scheduled", Labels: map[string]string{"app": "migrate", labelAppID: "app-1"}}}
	var manual batchv1.Job
	prepareManualRun(&manual, &models.App{ID: "app-1", Name: "migrate", Namespace: "migrate", Kind: models.AppKindJob}, "maya@acme.test")
	manual.Name, manual.UID = "migrate-run-abcde", "u-manual"
	other := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "other", UID: "u-other", Labels: map[string]string{"app": "migrate", labelAppID: "app-2"}}}
	all := []batchv1.Job{release, scheduled, manual, other}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/jobs") {
			_ = json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}})
			return
		}
		sel, err := labels.Parse(r.URL.Query().Get("labelSelector"))
		if err != nil {
			t.Errorf("selector: %v", err)
		}
		list := batchv1.JobList{TypeMeta: metav1.TypeMeta{Kind: "JobList", APIVersion: "batch/v1"}}
		for _, j := range all {
			if sel.Matches(labels.Set(j.Labels)) {
				list.Items = append(list.Items, j)
			}
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	s := &KubernetesService{clientset: cs}
	runs, err := s.ListRuns(context.Background(), &models.App{ID: "app-1", Name: "migrate", Namespace: "migrate", Kind: models.AppKindJobOnDeploy})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]models.RunTrigger{}
	for _, r := range runs {
		got[r.JobName] = r.Trigger
	}
	if len(got) != 3 || got["migrate"] != models.TriggerDeploy || got["migrate-123"] != models.TriggerDeploy || got["migrate-run-abcde"] != models.TriggerManual {
		t.Fatalf("runs: %+v", got)
	}
}

func TestSuspendedJobIsACancelledRun(t *testing.T) {
	suspend := true
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	job := batchv1.Job{ObjectMeta: metav1.ObjectMeta{UID: "u1", Name: "migrate"}, Spec: batchv1.JobSpec{Suspend: &suspend}}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at)}}
	run := mapJobToRun(&job, nil)
	if run.Status != models.RunCancelled || run.Reason != models.RunReasonCancelled || run.FinishedAt == nil || !run.FinishedAt.Equal(at) {
		t.Fatalf("%+v", run)
	}
}

func TestManualRunFromACancelledReleaseStarts(t *testing.T) {
	suspend := true
	live := &batchv1.Job{Spec: batchv1.JobSpec{Suspend: &suspend}}
	if job := jobFromJob(live); job.Spec.Suspend != nil {
		t.Fatal("copy would never start")
	}
	if !*live.Spec.Suspend {
		t.Fatal("changed the live Job")
	}
}

func TestRunTimeExcludesWaitingForAPod(t *testing.T) {
	created := time.Date(2026, 11, 5, 4, 16, 45, 0, time.UTC)
	started := created.Add(139 * time.Second)
	finished := started.Add(120 * time.Second)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "j", UID: "u", CreationTimestamp: metav1.NewTime(created)},
		Status:     batchv1.JobStatus{StartTime: &metav1.Time{Time: created}, Active: 1},
	}
	pod := func(state corev1.ContainerState) corev1.Pod {
		return corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: state}}}}
	}

	waiting := pod(corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}})
	if run := mapJobToRun(job, []corev1.Pod{waiting}); run.RunningAt != nil || !run.StartedAt.Equal(created) {
		t.Fatalf("waiting: %+v", run)
	}

	running := pod(corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}})
	if run := mapJobToRun(job, []corev1.Pod{running}); run.RunningAt == nil || !run.RunningAt.Equal(started) {
		t.Fatalf("running: %+v", run)
	}

	job.Status.Active, job.Status.Succeeded = 0, 1
	job.Status.CompletionTime = &metav1.Time{Time: finished}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(finished)}}
	done := pod(corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{StartedAt: metav1.NewTime(started), FinishedAt: metav1.NewTime(finished)}})
	run := mapJobToRun(job, []corev1.Pod{done})
	if run.DurationMS == nil || *run.DurationMS != 120000 {
		t.Fatalf("duration: %+v", run)
	}
}
