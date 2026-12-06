package kubernetes

import (
	"context"
	"fmt"
	appsv1 "k8s.io/api/apps/v1"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// AppService only type-asserts for this, so a missing method would quietly
// turn batch status sync off; fail the build instead.
var _ ports.BatchStatusReader = (*KubernetesService)(nil)

// GetCronJobStatus reads a cron or on-demand job's live status: paused,
// running or scheduled, with health from its most recent finished run.
func (s *KubernetesService) GetCronJobStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}
	cronJob, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Jobs started from the CronJob carry its pod labels, so app=<name>
	// finds scheduled and on-demand runs alike.
	jobs, err := clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{LabelSelector: fmt.Sprintf("app=%s", name)})
	if err != nil {
		return nil, err
	}
	return mapCronJobToApp(cronJob, jobs.Items), nil
}

// GetJobStatus reads a job-on-deploy Job's live status.
func (s *KubernetesService) GetJobStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}
	job, err := clientset.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return mapJobToApp(job), nil
}

// mapCronJobToApp: suspended is paused (an on-demand job is always
// suspended, so callers show it as on demand), an active run is running,
// anything else is scheduled. Health is the latest finished run's result;
// no runs yet counts as healthy.
func mapCronJobToApp(cronJob *batchv1.CronJob, jobs []batchv1.Job) *models.App {
	app := &models.App{
		Name: cronJob.Name, Namespace: cronJob.Namespace, Health: models.HealthHealthy,
		Image: podImage(cronJob.Spec.JobTemplate.Spec.Template.Spec),
	}
	switch {
	case len(cronJob.Status.Active) > 0:
		app.Status = models.AppStatusRunning
	case cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend:
		app.Status = models.AppStatusPaused
	default:
		app.Status = models.AppStatusScheduled
	}
	app.Replicas.Current = len(cronJob.Status.Active)

	var latest *batchv1.Job
	for i := range jobs {
		j := &jobs[i]
		finished := jobFinishedAt(j)
		if finished.IsZero() {
			continue
		}
		if latest == nil || finished.After(jobFinishedAt(latest).Time) {
			latest = j
		}
	}
	if latest != nil && jobFailed(latest) {
		app.Health = models.HealthUnhealthy
	}
	return app
}

func mapJobToApp(job *batchv1.Job) *models.App {
	app := &models.App{
		Name: job.Name, Namespace: job.Namespace,
		Image:        podImage(job.Spec.Template.Spec),
		LiveRevision: job.Spec.Template.Annotations[workloadRevisionAnnotation],
	}
	switch {
	case jobFailed(job):
		app.Status, app.Health = models.AppStatusFailed, models.HealthUnhealthy
	case jobSucceeded(job):
		app.Status, app.Health = models.AppStatusSucceeded, models.HealthHealthy
	case jobSuspended(job):
		app.Status, app.Health = models.AppStatusCancelled, models.HealthHealthy
	default:
		app.Status, app.Health = models.AppStatusRunning, models.HealthHealthy
	}
	app.Replicas.Current = int(job.Status.Active)
	return app
}

func podImage(spec corev1.PodSpec) string {
	if len(spec.Containers) == 0 {
		return ""
	}
	return spec.Containers[0].Image
}

func jobFailed(job *batchv1.Job) bool {
	return jobCondition(job, batchv1.JobFailed)
}

func jobSuspended(job *batchv1.Job) bool {
	return job.Spec.Suspend != nil && *job.Spec.Suspend
}

// jobSuspendedAt is when Kubernetes suspended the Job, or now if it hasn't yet.
func jobSuspendedAt(job *batchv1.Job) time.Time {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobSuspended && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime.Time
		}
	}
	return time.Now()
}

func jobSucceeded(job *batchv1.Job) bool {
	return jobCondition(job, batchv1.JobComplete)
}

func jobCondition(job *batchv1.Job, t batchv1.JobConditionType) bool {
	for _, c := range job.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// jobFinishedAt is when a run ended: its completion time, or the time its
// Failed condition was set (failed Jobs have no completion time).
func jobFinishedAt(job *batchv1.Job) metav1.Time {
	if job.Status.CompletionTime != nil {
		return *job.Status.CompletionTime
	}
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime
		}
	}
	return metav1.Time{}
}

// GetStatefulSetStatus reads a managed queue's live status.
func (s *KubernetesService) GetStatefulSetStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}
	set, err := clientset.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return mapStatefulSetToApp(set), nil
}

func mapStatefulSetToApp(set *appsv1.StatefulSet) *models.App {
	desired := int32(1)
	if set.Spec.Replicas != nil {
		desired = *set.Spec.Replicas
	}
	ready := set.Status.ReadyReplicas
	status := models.AppStatusDeploying
	if ready >= desired {
		status = models.AppStatusRunning
	}
	app := &models.App{
		Status:   status,
		Health:   deploymentHealth(desired, ready),
		Replicas: models.Replicas{Current: int(set.Status.Replicas), Desired: int(desired), Available: int(set.Status.AvailableReplicas), Ready: int(ready)},
	}
	if containers := set.Spec.Template.Spec.Containers; len(containers) > 0 {
		app.Image = containers[0].Image
	}
	return app
}

// ManagedQueueURL reads the connection URL from the queue's env Secret in its
// vCluster. "" until app-controller has copied the Secret there.
func (s *KubernetesService) ManagedQueueURL(ctx context.Context, queue *models.App) (string, error) {
	clientset, err := s.resolveClientset(ctx, queue.CloudSpaceID, queue.TenantCRName)
	if err != nil {
		return "", err
	}
	secret, err := clientset.CoreV1().Secrets(queue.Namespace).Get(ctx, models.EnvSecretName(queue.Name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(secret.Data[models.ManagedQueueURLKey]), nil
}
