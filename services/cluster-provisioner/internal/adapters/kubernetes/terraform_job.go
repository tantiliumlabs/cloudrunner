// Package kubernetes creates and polls one batchv1.Job per Terraform
// operation, mirroring build-service's KanikoRunner (internal/adapters/
// kubernetes/kaniko.go) almost line-for-line: a git-clone initContainer
// into a shared emptyDir, then a single main container that does the real
// work, in a dedicated namespace. The main container here runs the
// terraform-runner image (see cmd/terraform-runner in this same repo)
// instead of Kaniko.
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

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/ports"
)

// provisioningNamespace is the dedicated host-cluster namespace every
// Terraform Job runs in -- new for Phase 15, Tier 2, sibling to
// build-service's kubeopera-builds namespace convention.
const provisioningNamespace = "kubeopera-provisioning"

// terraformRunnerImage is the runner image (TERRAFORM_RUNNER_IMAGE). Pin
// an exact tag in deployments: the runner is built from the sibling
// terraform-runner module and nothing else references it, so bumping it is
// a deliberate config change.
func terraformRunnerImage() string {
	if v := os.Getenv("TERRAFORM_RUNNER_IMAGE"); v != "" {
		return v
	}
	return "ghcr.io/tantiliumlabs/cloudrunner/terraform-runner:latest"
}

const gitCloneImage = "alpine/git:2.45.2"

// gitopsRepoURL is the GitOps repo (GITOPS_REPO_URL) the runner clones for
// infrastructure/terraform -- the same repo host-cluster-controller's default
// GitOps path points at. Required: provisioning fails without it.
func gitopsRepoURL() string { return strings.TrimSpace(os.Getenv("GITOPS_REPO_URL")) }

// gitopsCredsSecretName is the same idempotently-provisioned Secret
// host-cluster-controller's pkg/flux.EnsureGitSecret seeds by copying the
// host cluster's own real flux-system credentials (Tier 1, 1.4/1.6) --
// reused here rather than provisioning a second, redundant credential, since
// both need nothing more than read access to the same repo.
const gitopsCredsSecretName = "gitops-iac-credentials"

type TerraformJobRunner struct {
	clientset *kubernetes.Clientset
}

func NewTerraformJobRunner() (*TerraformJobRunner, error) {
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
	return &TerraformJobRunner{clientset: clientset}, nil
}

func credentialSecretName(jobName string) string {
	return "provision-creds-" + jobName
}

func envConfigMapName(jobID string) string {
	return "provision-env-" + jobID
}

// ensureEnvConfigMap renders and stores the generated environment's
// main.tf/backend.tf (terraform_env_template.go) as a ConfigMap -- mounted
// into the Job below at exactly
// infrastructure/terraform/environments/<TerraformEnvironment>/ inside the
// cloned gitops-iac checkout, which the git-clone initContainer itself
// never populates (it's a brand-new directory, not something committed to
// that repo).
func (r *TerraformJobRunner) ensureEnvConfigMap(ctx context.Context, jobID string, job *domain.ProvisionJob) (string, error) {
	mainTF, err := RenderTerraformEnvironment(job)
	if err != nil {
		return "", fmt.Errorf("render environment main.tf: %w", err)
	}
	name := envConfigMapName(jobID)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: provisioningNamespace},
		Data: map[string]string{
			"main.tf":    mainTF,
			"backend.tf": renderBackendTF(job),
		},
	}
	if _, err := r.clientset.CoreV1().ConfigMaps(provisioningNamespace).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("create environment configmap: %w", err)
	}
	return name, nil
}

// StartJob provisions a short-lived credential Secret (deleted by Cleanup
// once the job reaches a terminal state -- mirrors KanikoRunner's ephemeral
// git-creds Secret lifecycle exactly), renders and stores the generated
// environment directory as a ConfigMap, and creates the Job. The clone
// initContainer checks out gitops-iac's infrastructure/terraform tree
// unmodified (for its existing modules/); the ConfigMap volume then
// populates the one new environments/<TerraformEnvironment> directory the
// terraform-runner container actually applies.
func (r *TerraformJobRunner) StartJob(ctx context.Context, job *domain.ProvisionJob, credential domain.CloudCredentialPayload) (string, error) {
	jobName := fmt.Sprintf("provision-%s", job.ID)

	if err := r.ensureCredentialSecret(ctx, jobName, credential); err != nil {
		return "", fmt.Errorf("provision credential secret: %w", err)
	}
	envConfigMap, err := r.ensureEnvConfigMap(ctx, job.ID, job)
	if err != nil {
		return "", fmt.Errorf("provision environment configmap: %w", err)
	}

	cloneScript := fmt.Sprintf(
		"git clone --depth=1 %s /workspace",
		shellQuoteExpand(authRepoURL(gitopsRepoURL())),
	)

	envDir := "/workspace/infrastructure/terraform/environments/" + job.TerraformEnvironment

	backoffLimit := int32(0)
	ttl := int32(86400) // kept a full day -- a failed apply's logs are the primary debugging surface until Tier 2 grows a richer UI
	env := []corev1.EnvVar{
		{Name: "TF_ENV_DIR", Value: envDir},
		{Name: "TF_VAR_region", Value: job.Region},
		{Name: "CLUSTER_ENVIRONMENT", Value: job.TerraformEnvironment},
		{Name: "STATE_BUCKET_PREFIX", Value: StateBucketPrefix()},
		// TOPOLOGY selects terraform-runner's kubeconfig-retrieval strategy
		// once apply succeeds: vanilla_kubeadm polls SSM for the control
		// plane's own asynchronously-published admin_kubeconfig; eks reads
		// the (synchronously available) cluster_endpoint/cluster_name/
		// cluster_ca_certificate outputs and constructs the kubeconfig
		// directly -- see terraform-runner/cmd/runner/main.go.
		{Name: "TOPOLOGY", Value: string(job.Topology)},
		{Name: "OUTPUT_NAMESPACE", Value: provisioningNamespace},
		{Name: "OUTPUT_SECRET_NAME", Value: ports.OutputsSecretName(job.ID)},
		{
			Name: "AWS_ACCESS_KEY_ID",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: credentialSecretName(jobName)},
					Key:                  "access_key_id",
					Optional:             boolPtr(true),
				},
			},
		},
		{
			Name: "AWS_SECRET_ACCESS_KEY",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: credentialSecretName(jobName)},
					Key:                  "secret_access_key",
					Optional:             boolPtr(true),
				},
			},
		},
		{
			Name: "AWS_ROLE_ARN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: credentialSecretName(jobName)},
					Key:                  "role_arn",
					Optional:             boolPtr(true),
				},
			},
		},
	}

	jobSpec := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: provisioningNamespace,
			Labels:    map[string]string{"app": "terraform-provision", "provision-job-id": job.ID, "cluster-id": job.ClusterID},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					// terraform-runner's own ServiceAccount, granted
					// secrets:create/update scoped to provisioningNamespace
					// only -- how Outputs' write-back actually lands (see
					// this namespace's RBAC in gitops).
					ServiceAccountName: "terraform-runner",
					RestartPolicy:      corev1.RestartPolicyNever,
					InitContainers: []corev1.Container{
						{
							Name:    "clone",
							Image:   gitCloneImage,
							Command: []string{"sh", "-c", cloneScript},
							Env:     cloneEnv(jobName),
							VolumeMounts: []corev1.VolumeMount{
								{Name: "workspace", MountPath: "/workspace"},
							},
						},
					},
					Containers: []corev1.Container{
						{
							Name:  "terraform",
							Image: terraformRunnerImage(),
							Env:   env,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "workspace", MountPath: "/workspace"},
								// Nested under the "workspace" mount above --
								// k8s mounts each VolumeMount independently, so
								// this only shadows the one new environments/
								// <name> subdirectory the git clone never
								// populated; everything else the clone checked
								// out (modules/, other environments/) is
								// untouched.
								{Name: "generated-env", MountPath: envDir},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "generated-env",
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{Name: envConfigMap},
								},
							},
						},
						{Name: "workspace", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
					},
				},
			},
		},
	}

	if _, err := r.clientset.BatchV1().Jobs(provisioningNamespace).Create(ctx, jobSpec, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("create terraform job: %w", err)
	}
	return jobName, nil
}

func (r *TerraformJobRunner) JobStatus(ctx context.Context, jobName string) (domain.ProvisionStatus, string, error) {
	job, err := r.clientset.BatchV1().Jobs(provisioningNamespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.StatusFailed, "provisioning job no longer exists", nil
		}
		return "", "", fmt.Errorf("get job %s: %w", jobName, err)
	}

	if job.Status.Succeeded > 0 {
		return domain.StatusSucceeded, "", nil
	}
	if job.Status.Failed > 0 {
		return domain.StatusFailed, r.podFailureReason(ctx, jobName), nil
	}
	if job.Status.Active > 0 {
		return domain.StatusApplying, "", nil
	}
	return domain.StatusPlanning, "", nil
}

func (r *TerraformJobRunner) podFailureReason(ctx context.Context, jobName string) string {
	pods, err := r.clientset.CoreV1().Pods(provisioningNamespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil || len(pods.Items) == 0 {
		return "terraform apply failed"
	}
	if tail := r.containerLogTail(ctx, pods.Items[0].Name, "terraform"); tail != "" {
		return tail
	}
	return "terraform apply failed"
}

func (r *TerraformJobRunner) containerLogTail(ctx context.Context, podName, containerName string) string {
	tailLines := int64(100)
	req := r.clientset.CoreV1().Pods(provisioningNamespace).GetLogs(podName, &corev1.PodLogOptions{Container: containerName, TailLines: &tailLines})
	stream, err := req.Stream(ctx)
	if err != nil {
		return ""
	}
	defer stream.Close()
	buf := readAll(stream)
	return strings.TrimSpace(string(buf))
}

// Logs returns the terraform container's full log output -- a plain
// synchronous fetch, not a stream (see ports.TerraformRunner's doc comment
// for why).
func (r *TerraformJobRunner) Logs(ctx context.Context, jobName string) (string, error) {
	pods, err := r.clientset.CoreV1().Pods(provisioningNamespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return "", fmt.Errorf("list pods for job %s: %w", jobName, err)
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pod found for job %s", jobName)
	}
	req := r.clientset.CoreV1().Pods(provisioningNamespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{Container: "terraform"})
	stream, err := req.Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("stream logs: %w", err)
	}
	defer stream.Close()
	return string(readAll(stream)), nil
}

// Outputs reads the Secret the terraform-runner container itself wrote
// (via its own in-cluster ServiceAccount, not this process) once apply
// succeeds -- ok=false, no error, if it doesn't exist yet.
func (r *TerraformJobRunner) Outputs(ctx context.Context, jobName string) (string, bool, error) {
	jobID := strings.TrimPrefix(jobName, "provision-")
	secret, err := r.clientset.CoreV1().Secrets(provisioningNamespace).Get(ctx, ports.OutputsSecretName(jobID), metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get outputs secret: %w", err)
	}
	kubeconfig, ok := secret.Data["kubeconfig"]
	if !ok {
		return "", false, nil
	}
	return string(kubeconfig), true, nil
}

// Cleanup removes the job's ephemeral credential Secret -- the outputs
// Secret (if any) deliberately stays, since host-cluster-controller still
// needs to read it after this point.
func (r *TerraformJobRunner) Cleanup(ctx context.Context, jobName string) error {
	err := r.clientset.CoreV1().Secrets(provisioningNamespace).Delete(ctx, credentialSecretName(jobName), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete credential secret: %w", err)
	}
	return nil
}

func (r *TerraformJobRunner) ensureCredentialSecret(ctx context.Context, jobName string, credential domain.CloudCredentialPayload) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: credentialSecretName(jobName), Namespace: provisioningNamespace},
		StringData: map[string]string{
			"access_key_id":     credential.AccessKeyID,
			"secret_access_key": credential.SecretAccessKey,
			"role_arn":          credential.RoleARN,
			"external_id":       credential.ExternalID,
		},
		Type: corev1.SecretTypeOpaque,
	}
	if _, err := r.clientset.CoreV1().Secrets(provisioningNamespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create credential secret: %w", err)
	}
	return nil
}

func cloneEnv(jobName string) []corev1.EnvVar {
	return []corev1.EnvVar{{
		Name: "GIT_TOKEN",
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: gitopsCredsSecretName},
				Key:                  "password",
				Optional:             boolPtr(true),
			},
		},
	}}
}

// authRepoURL embeds a $GIT_TOKEN reference for the clone script -- the
// actual credential only ever enters the container via the Secret-sourced
// env var, never literally in the command string (mirrors KanikoRunner's
// identical convention). gitopsCredsSecretName holds HTTPS username+
// password (a PAT), confirmed live against the real flux-system Secret
// during Tier 1 -- not SSH.
func authRepoURL(repoURL string) string {
	return strings.Replace(repoURL, "https://", "https://x-access-token:${GIT_TOKEN}@", 1)
}

func shellQuoteExpand(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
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
