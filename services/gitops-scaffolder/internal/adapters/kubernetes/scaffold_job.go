// Package kubernetes creates and polls one batchv1.Job per generate-gitops-
// env run, mirroring cluster-provisioner's TerraformJobRunner (internal/
// adapters/kubernetes/terraform_job.go) almost line-for-line: a single
// container (no separate git-clone initContainer here -- unlike Terraform's
// job, which needs the *existing* modules/ directory from a plain clone, a
// scaffold run's own scaffold-runner binary does the clone itself, since it
// also needs to commit and push back into the same checkout afterward,
// which an initContainer boundary would make awkward) running the
// scaffold-runner image (gitops/fluxcd/tools/scaffold-runner in the
// gitops-iac repo -- a separate Go binary that drives
// tools/generate-gitops-env's two-pass sequencing against a real target
// cluster, see that tool's own README for the full flow).
package kubernetes

import (
	"context"
	"fmt"
	"os"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/services/gitops-scaffolder/internal/core/domain"
)

// scaffoldNamespace is the dedicated host-cluster namespace every scaffold
// Job runs in -- reuses cluster-provisioner's existing kubeopera-provisioning
// namespace rather than adding a new one: both are "ops-tooling Jobs
// producing infrastructure for a HostCluster" in the same sense, and
// RBAC/quota for that namespace already exists.
const scaffoldNamespace = "kubeopera-provisioning"

// scaffoldRunnerImage is the runner image (SCAFFOLD_RUNNER_IMAGE). Pin an
// exact tag in deployments.
func scaffoldRunnerImage() string {
	if v := os.Getenv("SCAFFOLD_RUNNER_IMAGE"); v != "" {
		return v
	}
	return "ghcr.io/tantiliumlabs/cloudrunner/scaffold-runner:latest"
}

// defaultGitOpsRepoURL/defaultGitCredsSecretName mirror
// cluster-provisioner's identical gitopsRepoURL/gitopsCredsSecretName
// constants -- the platform's own default target repo + credentials, used
// whenever a ScaffoldJob's GitRepoURL/GitCredentialSecretRef are empty
// (Phase 17 Stage 4's confirmed default-repo path).
const (
	defaultGitCredsSecretName = "gitops-iac-credentials"
)

type ScaffoldJobRunner struct {
	clientset *kubernetes.Clientset
}

func NewScaffoldJobRunner() (*ScaffoldJobRunner, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		kubeconfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(),
			&clientcmd.ConfigOverrides{},
		)
		cfg, err = kubeconfig.ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("load kubeconfig: %w", err)
		}
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build clientset: %w", err)
	}
	return &ScaffoldJobRunner{clientset: clientset}, nil
}

// StartJob creates the scaffold-runner Job. Everything it needs (target
// kubeconfig, git credentials, registry pull credential) is passed as
// Secret references already resolved by host-cluster-controller -- this
// runner never resolves a credential itself, only mounts what it's told to
// (matching cluster-provisioner's identical "caller resolves, this layer
// only mounts" boundary).
func (r *ScaffoldJobRunner) StartJob(ctx context.Context, job *domain.ScaffoldJob) (string, error) {
	jobName := fmt.Sprintf("scaffold-%s", job.ID)

	gitRepoURL := job.GitRepoURL
	if gitRepoURL == "" {
		gitRepoURL = strings.TrimSpace(os.Getenv("GITOPS_REPO_URL"))
	}
	if gitRepoURL == "" {
		return "", fmt.Errorf("no GitOps repo: the job has none and GITOPS_REPO_URL is unset")
	}
	gitCredsSecret := job.GitCredentialSecretRef
	if gitCredsSecret == "" {
		gitCredsSecret = defaultGitCredsSecretName
	}
	registryPullSecret := job.RegistryPullSecretRef
	if registryPullSecret == "" {
		registryPullSecret = envOr("REGISTRY_PULL_SECRET_NAME", "default-registry-pull")
	}

	env := []corev1.EnvVar{
		{Name: "SLUG", Value: job.Slug},
		{Name: "CLUSTER_ID", Value: job.ClusterID},
		{Name: "DOMAIN", Value: job.Domain},
		{Name: "REGION", Value: job.Region},
		{Name: "GIT_REPO_URL", Value: gitRepoURL},
		{Name: "GIT_BRANCH", Value: job.GitBranch},
		{
			Name: "GIT_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: gitCredsSecret},
					Key:                  "password",
					Optional:             boolPtr(true),
				},
			},
		},
		{
			Name: "REGISTRY_USERNAME",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: registryPullSecret},
					Key:                  "username",
					Optional:             boolPtr(true),
				},
			},
		},
		{
			Name: "REGISTRY_PASSWORD",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: registryPullSecret},
					Key:                  "password",
					Optional:             boolPtr(true),
				},
			},
		},
	}

	backoffLimit := int32(0)
	ttl := int32(86400) // kept a full day -- a failed run's logs are the primary debugging surface, same reasoning as cluster-provisioner's identical TTL

	jobSpec := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: scaffoldNamespace,
			Labels:    map[string]string{"app": "gitops-scaffold", "scaffold-job-id": job.ID, "cluster-id": job.ClusterID},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					// scaffold-runner's own ServiceAccount, granted read access
					// to the target-kubeconfig Secret named on the job (via
					// TargetKubeconfigSecretRef) -- scoped narrowly, mirroring
					// terraform-runner's own least-privilege ServiceAccount.
					ServiceAccountName: "scaffold-runner",
					RestartPolicy:      corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{
							Name:  "scaffold",
							Image: scaffoldRunnerImage(),
							Env:   env,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "target-kubeconfig", MountPath: "/var/run/secrets/target-kubeconfig", ReadOnly: true},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "target-kubeconfig",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{SecretName: job.TargetKubeconfigSecretRef},
							},
						},
					},
				},
			},
		},
	}

	if _, err := r.clientset.BatchV1().Jobs(scaffoldNamespace).Create(ctx, jobSpec, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("create scaffold job: %w", err)
	}
	return jobName, nil
}

func (r *ScaffoldJobRunner) JobStatus(ctx context.Context, jobName string) (domain.ScaffoldStatus, string, error) {
	job, err := r.clientset.BatchV1().Jobs(scaffoldNamespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.StatusFailed, "scaffold job no longer exists", nil
		}
		return "", "", fmt.Errorf("get job %s: %w", jobName, err)
	}

	if job.Status.Succeeded > 0 {
		return domain.StatusSucceeded, "", nil
	}
	if job.Status.Failed > 0 {
		return domain.StatusFailed, r.podFailureReason(ctx, jobName), nil
	}
	return domain.StatusRunning, "", nil
}

func (r *ScaffoldJobRunner) podFailureReason(ctx context.Context, jobName string) string {
	pods, err := r.clientset.CoreV1().Pods(scaffoldNamespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil || len(pods.Items) == 0 {
		return "scaffold run failed"
	}
	if tail := r.containerLogTail(ctx, pods.Items[0].Name); tail != "" {
		return tail
	}
	return "scaffold run failed"
}

func (r *ScaffoldJobRunner) containerLogTail(ctx context.Context, podName string) string {
	tailLines := int64(100)
	req := r.clientset.CoreV1().Pods(scaffoldNamespace).GetLogs(podName, &corev1.PodLogOptions{Container: "scaffold", TailLines: &tailLines})
	stream, err := req.Stream(ctx)
	if err != nil {
		return ""
	}
	defer stream.Close()
	return strings.TrimSpace(string(readAll(stream)))
}

// Logs returns the scaffold container's full log output -- a plain
// synchronous fetch, matching cluster-provisioner's identical convention.
func (r *ScaffoldJobRunner) Logs(ctx context.Context, jobName string) (string, error) {
	pods, err := r.clientset.CoreV1().Pods(scaffoldNamespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return "", fmt.Errorf("list pods for job %s: %w", jobName, err)
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pod found for job %s", jobName)
	}
	req := r.clientset.CoreV1().Pods(scaffoldNamespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{Container: "scaffold"})
	stream, err := req.Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("stream logs: %w", err)
	}
	defer stream.Close()
	return string(readAll(stream)), nil
}

// Cleanup is a no-op today -- unlike cluster-provisioner (which mounts a
// short-lived per-job credential Secret it creates itself), every Secret a
// scaffold Job mounts is caller-managed (host-cluster-controller's own
// target-kubeconfig Secret, the platform's long-lived git/registry
// credentials) -- nothing job-scoped to clean up.
func (r *ScaffoldJobRunner) Cleanup(ctx context.Context, jobName string) error {
	return nil
}

func boolPtr(b bool) *bool { return &b }

func readAll(stream interface{ Read([]byte) (int, error) }) []byte {
	buf := make([]byte, 0, 64*1024)
	chunk := make([]byte, 4096)
	for {
		n, err := stream.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			break
		}
	}
	return buf
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
