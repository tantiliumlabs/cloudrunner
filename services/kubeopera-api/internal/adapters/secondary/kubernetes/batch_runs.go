package kubernetes

import (
	"context"
	"fmt"
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

var _ ports.JobRunner = (*KubernetesService)(nil)

const (
	labelTrigger          = "kubeopera.io/trigger"
	annotationTriggeredBy = "kubeopera.io/triggered-by"
	// Same annotation kubectl create job --from sets.
	annotationInstantiate = "cronjob.kubernetes.io/instantiate"
	// Job names are limited to 63 characters, and Kubernetes appends five to
	// the generated name.
	maxRunNamePrefix = 52
)

// Labels Kubernetes adds to a Job and its pods. A copy must not carry them:
// they tie the pods to the original Job.
var jobOwnedLabels = []string{"controller-uid", "job-name", "batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name"}

func (s *KubernetesService) ListRuns(ctx context.Context, app *models.App) ([]*models.AppRun, error) {
	clientset, err := s.resolveClientset(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return nil, err
	}
	// Not app=<name>: only a CronJob's Jobs inherit that from their pod
	// template. A run-after-deploy Job has labels of its own without it.
	selector := fmt.Sprintf("%s=%s", labelAppID, app.ID)
	jobs, err := clientset.BatchV1().Jobs(app.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	pods, err := clientset.CoreV1().Pods(app.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	byJob := map[string][]corev1.Pod{}
	for _, p := range pods.Items {
		name := p.Labels["job-name"]
		byJob[name] = append(byJob[name], p)
	}
	runs := make([]*models.AppRun, 0, len(jobs.Items))
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if job.DeletionTimestamp != nil {
			continue
		}
		runs = append(runs, mapJobToRun(job, byJob[job.Name]))
	}
	return runs, nil
}

func (s *KubernetesService) StartRun(ctx context.Context, app *models.App, triggeredBy string) (*models.AppRun, error) {
	clientset, err := s.resolveClientset(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return nil, err
	}
	var job *batchv1.Job
	if app.EffectiveKind() == models.AppKindJobOnDeploy {
		live, err := clientset.BatchV1().Jobs(app.Namespace).Get(ctx, app.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		job = jobFromJob(live)
	} else {
		cronJob, err := clientset.BatchV1().CronJobs(app.Namespace).Get(ctx, app.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		job = jobFromCronJob(cronJob)
	}
	prepareManualRun(job, app, triggeredBy)
	created, err := clientset.BatchV1().Jobs(app.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	return mapJobToRun(created, nil), nil
}

func (s *KubernetesService) CancelRun(ctx context.Context, app *models.App, jobName string) error {
	clientset, err := s.resolveClientset(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return err
	}
	foreground := metav1.DeletePropagationForeground
	err = clientset.BatchV1().Jobs(app.Namespace).Delete(ctx, jobName, metav1.DeleteOptions{PropagationPolicy: &foreground})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// SuspendRun stops the Job's pods and keeps the Job. The manifest in git doesn't
// set suspend, so Flux leaves it alone, and the next release replaces the Job.
func (s *KubernetesService) SuspendRun(ctx context.Context, app *models.App, jobName string) error {
	clientset, err := s.resolveClientset(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return err
	}
	_, err = clientset.BatchV1().Jobs(app.Namespace).Patch(ctx, jobName, types.MergePatchType, []byte(`{"spec":{"suspend":true}}`), metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (s *KubernetesService) RunPods(ctx context.Context, app *models.App, jobName string) ([]string, error) {
	clientset, err := s.resolveClientset(ctx, app.CloudSpaceID, app.TenantCRName)
	if err != nil {
		return nil, err
	}
	pods, err := clientset.CoreV1().Pods(app.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.Before(&pods.Items[j].CreationTimestamp)
	})
	names := make([]string, 0, len(pods.Items))
	for _, p := range pods.Items {
		names = append(names, p.Name)
	}
	return names, nil
}

// jobFromCronJob is what kubectl create job --from=cronjob does. Owned by the
// CronJob, so the CronJob's history limits and concurrency policy see it.
func jobFromCronJob(cronJob *batchv1.CronJob) *batchv1.Job {
	tpl := cronJob.Spec.JobTemplate
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      copyMap(tpl.Labels),
			Annotations: copyMap(tpl.Annotations),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(cronJob, batchv1.SchemeGroupVersion.WithKind("CronJob")),
			},
		},
		Spec: *tpl.Spec.DeepCopy(),
	}
	job.Annotations[annotationInstantiate] = "manual"
	return job
}

// jobFromJob copies a run-after-deploy Job, leaving out what Kubernetes set
// on the original so the copy gets its own pods.
func jobFromJob(live *batchv1.Job) *batchv1.Job {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Labels: copyMap(live.Labels), Annotations: map[string]string{}},
		Spec:       *live.Spec.DeepCopy(),
	}
	job.Spec.Selector, job.Spec.ManualSelector = nil, nil
	// The original may be a cancelled release: this run has to start.
	job.Spec.Suspend = nil
	for _, l := range jobOwnedLabels {
		delete(job.Labels, l)
		delete(job.Spec.Template.Labels, l)
	}
	return job
}

func prepareManualRun(job *batchv1.Job, app *models.App, triggeredBy string) {
	prefix := app.Name
	if len(prefix) > maxRunNamePrefix-len("-run-") {
		prefix = prefix[:maxRunNamePrefix-len("-run-")]
	}
	job.GenerateName = prefix + "-run-"
	job.Namespace = app.Namespace
	if job.Labels == nil {
		job.Labels = map[string]string{}
	}
	if job.Annotations == nil {
		job.Annotations = map[string]string{}
	}
	job.Labels["app"] = app.Name
	job.Labels[labelAppID] = app.ID
	job.Labels[labelTrigger] = string(models.TriggerManual)
	if triggeredBy != "" {
		job.Annotations[annotationTriggeredBy] = triggeredBy
	}
	// Flux doesn't own a copy, so it can be cleaned up like a scheduled run.
	if ttl := models.ApplyWorkloadDefaults(app.EffectiveKind(), app.Workload).TTLSeconds; ttl != nil {
		seconds := int32(*ttl)
		job.Spec.TTLSecondsAfterFinished = &seconds
	}
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// mapJobToRun reads a run from its Job, and from its pods why it failed.
func mapJobToRun(job *batchv1.Job, pods []corev1.Pod) *models.AppRun {
	run := &models.AppRun{
		ID: string(job.UID), JobName: job.Name, Status: models.RunRunning,
		Trigger: runTrigger(job), TriggeredBy: job.Annotations[annotationTriggeredBy],
		StartedAt: job.CreationTimestamp.Time,
		Attempts:  int(job.Status.Active + job.Status.Failed + job.Status.Succeeded),
		Revision:  job.Spec.Template.Annotations[workloadRevisionAnnotation],
	}
	if job.Status.StartTime != nil {
		run.StartedAt = job.Status.StartTime.Time
	}
	if run.Revision == "" {
		run.Revision = podImage(job.Spec.Template.Spec)
	}
	run.RunningAt = firstPodStart(pods)
	finished := jobFinishedAt(job)
	switch {
	case jobFailed(job):
		run.Finish(models.RunFailed, jobFailureReason(job), finished.Time)
	case jobSucceeded(job):
		at := finished.Time
		if at.IsZero() {
			at = run.StartedAt
		}
		run.Finish(models.RunSucceeded, "", at)
	case jobSuspended(job):
		run.Finish(models.RunCancelled, models.RunReasonCancelled, jobSuspendedAt(job))
	}
	if run.Status == models.RunRunning {
		return run
	}
	if code, reason, ok := lastExit(pods); ok {
		run.ExitCode = &code
		if run.Status == models.RunFailed && reason == models.RunReasonOOMKilled {
			run.Reason = reason
		}
	}
	return run
}

// firstPodStart is when the earliest of a run's containers started, running or
// since finished. Nil while the pods are still waiting.
func firstPodStart(pods []corev1.Pod) *time.Time {
	var first *time.Time
	consider := func(t metav1.Time) {
		if !t.IsZero() && (first == nil || t.Time.Before(*first)) {
			at := t.Time
			first = &at
		}
	}
	for i := range pods {
		for _, c := range pods[i].Status.ContainerStatuses {
			if c.State.Running != nil {
				consider(c.State.Running.StartedAt)
			}
			if c.State.Terminated != nil {
				consider(c.State.Terminated.StartedAt)
			}
		}
	}
	return first
}

func runTrigger(job *batchv1.Job) models.RunTrigger {
	if t := job.Labels[labelTrigger]; t != "" {
		return models.RunTrigger(t)
	}
	if owner := metav1.GetControllerOf(job); owner != nil && owner.Kind == "CronJob" {
		return models.TriggerSchedule
	}
	return models.TriggerDeploy
}

func jobFailureReason(job *batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return c.Reason
		}
	}
	return ""
}

// lastExit is how the newest attempt's container ended.
func lastExit(pods []corev1.Pod) (code int, reason string, ok bool) {
	var newest *corev1.ContainerStateTerminated
	for i := range pods {
		for _, c := range pods[i].Status.ContainerStatuses {
			t := c.State.Terminated
			if t != nil && (newest == nil || t.FinishedAt.After(newest.FinishedAt.Time)) {
				newest = t
			}
		}
	}
	if newest == nil {
		return 0, "", false
	}
	return int(newest.ExitCode), newest.Reason, true
}
