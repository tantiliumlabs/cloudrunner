package kubernetes

import (
	"context"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// buildNamespace is the dedicated host-cluster namespace every Kaniko Job
// runs in, deliberately never inside a tenant vCluster -- keeps build
// privileges and capacity centrally managed, per the original spec.
const buildNamespace = "kubeopera-builds"

// registryPushSecretName is the per-tenant dockerconfigjson Secret
// authorizing pushes to imageRegistry, scoped to exactly that tenant's own
// "tenant-<id>/*" path by auth-service's token issuer (Stage 1/2) --
// replaces an earlier single shared GHCR credential (kaniko-registry-creds,
// now unused by this code path but left deployed, not deleted, in case of
// rollback). Provisioned once per tenant by kubeopera-api (Stage 5),
// computed by name here, never looked up at runtime -- this build namespace
// never sees the credential's plaintext, only its Secret name.
func registryPushSecretName(tenantID string) string {
	return "tenant-" + tenantID + "-registry-push"
}

// kanikoImage is pinned to an exact version, matching this platform's
// convention of never floating on `:latest` for anything it deploys.
const kanikoImage = "gcr.io/kaniko-project/executor:v1.23.2"

// kanikoResources: with no requests a build was BestEffort and got
// whatever CPU a busy 2-vCPU worker had left (0.14 CPU, ~10 minutes for a
// small React app). The requests fit beside a full worker's other pods; no
// CPU limit, so a build still uses any spare CPU. A JS build peaked at
// ~900Mi, hence the memory limit's headroom.
var kanikoResources = corev1.ResourceRequirements{
	Requests: corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("500m"),
		corev1.ResourceMemory: resource.MustParse("1Gi"),
	},
	Limits: corev1.ResourceList{
		corev1.ResourceMemory: resource.MustParse("3Gi"),
	},
}

// gitCloneImage does the actual repo checkout into the shared workspace
// volume before Kaniko builds from it -- see StartBuild's comment for why
// Kaniko's own built-in git:// context support isn't used.
const gitCloneImage = "alpine/git:2.45.2"

type KanikoRunner struct {
	clientset kubernetes.Interface
}

// LoadConfig returns the in-cluster config, falling back to the local
// kubeconfig for development.
func LoadConfig() (*rest.Config, error) {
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
	return cfg, nil
}

func NewKanikoRunner() (*KanikoRunner, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build clientset: %w", err)
	}
	return &KanikoRunner{clientset: clientset}, nil
}

// StartBuild creates one Kaniko Job. Uses Kaniko's built-in git context
// support (--context=git://...#ref) originally, but that maps to go-git's
// literal git:// (unencrypted, port 9418) transport, which GitHub retired
// in March 2022 -- live-confirmed this fails even against a public repo
// ("error resolving source context: authentication required", Kaniko's
// go-git client trying and failing to negotiate that protocol, not an
// actual credentials problem). Uses an explicit git-clone initContainer
// into a shared emptyDir instead -- the well-documented, version-
// independent pattern for Kaniko + GitHub -- with Kaniko then building
// from that local checkout (--context=dir:///workspace). Still one Job,
// just two containers instead of one.
func (k *KanikoRunner) StartBuild(ctx context.Context, b *domain.Build, gitToken string) (string, error) {
	jobName := fmt.Sprintf("build-%s", b.ID)

	// Plain URL for the clone command's own arguments (safe to have in the
	// Job spec, which is visible to anyone who can `kubectl get job -o
	// yaml`); the actual credential, when present, only ever enters the
	// container via a Secret-sourced env var the shell script references
	// as $GIT_TOKEN -- it never appears literally in the command string.
	repoURL := fmt.Sprintf("https://github.com/%s.git", strings.TrimSuffix(b.Repository, ".git"))
	authRepoURL := repoURL
	var cloneEnv []corev1.EnvVar

	// b.GitSecretName (set by CreateBuildFromConfig) takes priority: it
	// points at a persistent, already-provisioned Secret for a registered
	// private-repo config -- reuse it directly, don't create a new
	// ephemeral one. Otherwise, a caller-supplied gitToken (CreateBuild's
	// direct API path) gets its own one-off ephemeral Secret, cleaned up
	// by CleanupBuild once this build finishes.
	secretRefName := b.GitSecretName
	if secretRefName == "" && gitToken != "" {
		secretRefName = gitCredsSecretName(jobName)
		if err := k.ensureGitCredsSecret(ctx, jobName, gitToken); err != nil {
			return "", fmt.Errorf("provision git credentials: %w", err)
		}
	}
	if secretRefName != "" {
		authRepoURL = fmt.Sprintf("https://x-access-token:${GIT_TOKEN}@github.com/%s.git", strings.TrimSuffix(b.Repository, ".git"))
		cloneEnv = []corev1.EnvVar{{
			Name: "GIT_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secretRefName},
					Key:                  "GIT_TOKEN",
				},
			},
		}}
	}

	var cloneScript string
	if b.Commit != "" {
		// A shallow clone of the default branch won't necessarily contain
		// an arbitrary commit -- fetch it specifically, then check it out.
		// Note: the auth-embedded URL is only used for clone/fetch, never
		// echoed or logged by this script.
		cloneScript = fmt.Sprintf(
			"git clone --no-checkout %s /workspace && cd /workspace && git fetch --depth=1 origin %s && git checkout %s",
			shellQuoteExpand(authRepoURL), shellQuote(b.Commit), shellQuote(b.Commit),
		)
	} else {
		cloneScript = fmt.Sprintf("git clone --depth=1 --branch=%s %s /workspace", shellQuote(b.Branch), shellQuoteExpand(authRepoURL))
	}

	// Record what was actually checked out, so the pipeline run shows the
	// real commit even when nothing upstream could resolve it (a private
	// repo built with no token at request time). Only on success: a failed
	// clone's diagnostics come from its logs (podFailureReason).
	cloneScript += " && " + clonedCommitCmd

	kanikoContext := "dir:///workspace"
	args := []string{
		"--context=" + kanikoContext,
		"--dockerfile=" + b.DockerfilePath,
		"--destination=" + b.ImageRef,
		// Snapshot by re-scanning changed paths instead of hashing every
		// file after each step, and skip compressing the layer cache: on
		// a Node app the full-filesystem snapshot alone took ~3.5 minutes.
		"--snapshot-mode=redo",
		"--compressed-caching=false",
	}
	if b.BuildContext != "" && b.BuildContext != "." {
		args = append(args, "--context-sub-path="+b.BuildContext)
	}

	backoffLimit := int32(0)
	ttl := int32(3600)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: buildNamespace,
			Labels:    map[string]string{"app": "kaniko-build", "build-id": b.ID, "tenant-id": b.TenantID},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					InitContainers: []corev1.Container{
						{
							Name:    "clone",
							Image:   gitCloneImage,
							Command: []string{"sh", "-c", cloneScript},
							Env:     cloneEnv,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "workspace", MountPath: "/workspace"},
							},
						},
					},
					Containers: []corev1.Container{
						{
							Name:      "kaniko",
							Image:     kanikoImage,
							Args:      args,
							Resources: kanikoResources,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "docker-config", MountPath: "/kaniko/.docker"},
								{Name: "workspace", MountPath: "/workspace"},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "docker-config",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: registryPushSecretName(b.TenantID),
									Items:      []corev1.KeyToPath{{Key: ".dockerconfigjson", Path: "config.json"}},
								},
							},
						},
						{
							Name:         "workspace",
							VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
						},
					},
				},
			},
		},
	}

	if _, err := k.clientset.BatchV1().Jobs(buildNamespace).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("create kaniko job: %w", err)
	}
	return jobName, nil
}

// shellQuote wraps a value in single quotes for safe inclusion in the
// sh -c clone script -- repository/branch/commit values are trusted
// (server-computed, tenant_id-scoped) but this avoids any shell-injection
// surface regardless.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellQuoteExpand double-quotes s -- unlike shellQuote's single quotes,
// double quotes still let the shell expand a $VAR reference inside,
// which authRepoURL's embedded ${GIT_TOKEN} depends on. Live-confirmed
// this was a real bug: single-quoting authRepoURL meant GIT_TOKEN never
// expanded at all, so git received the literal text "${GIT_TOKEN}" as
// the password and GitHub correctly rejected it as an invalid token.
// Deliberately does NOT escape "$" -- the one "$" this string carries
// (inside "${GIT_TOKEN}") is exactly the expansion this function exists
// to allow; a github.com repo path never contains another one.
func shellQuoteExpand(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
}

func (k *KanikoRunner) JobStatus(ctx context.Context, jobName string) (domain.BuildStatus, string, error) {
	job, err := k.clientset.BatchV1().Jobs(buildNamespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.StatusFailed, "build job no longer exists", nil
		}
		return "", "", fmt.Errorf("get job %s: %w", jobName, err)
	}

	if job.Status.Succeeded > 0 {
		return domain.StatusSucceeded, "", nil
	}
	if job.Status.Failed > 0 {
		errMsg := k.podFailureReason(ctx, jobName)
		return domain.StatusFailed, errMsg, nil
	}
	if job.Status.Active > 0 {
		return domain.StatusBuilding, "", nil
	}
	return domain.StatusQueued, "", nil
}

// StageTimestamps reads the Job's pod directly to derive the real
// start/finish boundaries of its two phases -- "clone" (the git-clone
// initContainer) and "build-and-push" (the kaniko main container, which
// does both in one step; Kaniko exposes no separate signal for when the
// build ends and the push begins). JobStatus/podFailureReason only ever
// look at terminal exit codes and log text; this is the first read path
// in this file to look at a container's *timing* rather than just whether
// it failed. Best-effort: an untracked-yet container reports "queued".
// clonedCommitCmd writes "<sha>\x1f<author>\x1f<subject>" to the clone
// container's termination message (see parseClonedCommit).
const clonedCommitCmd = `git -C /workspace log -1 --format='%H%x1f%an%x1f%s' > /dev/termination-log`

// parseClonedCommit reads clonedCommitCmd's output; nil if it isn't one.
func parseClonedCommit(msg string) *domain.ClonedCommit {
	parts := strings.SplitN(strings.TrimRight(msg, "\n"), "\x1f", 3)
	if len(parts) != 3 || !isHexSHA(parts[0]) {
		return nil
	}
	return &domain.ClonedCommit{SHA: parts[0], Author: parts[1], Message: parts[2]}
}

func isHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (k *KanikoRunner) StageTimestamps(ctx context.Context, jobName string) (clone, buildAndPush domain.StageState, err error) {
	clone.Status = "queued"
	buildAndPush.Status = "queued"

	pods, listErr := k.clientset.CoreV1().Pods(buildNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if listErr != nil {
		return clone, buildAndPush, fmt.Errorf("list pods for job %s: %w", jobName, listErr)
	}
	if len(pods.Items) == 0 {
		return clone, buildAndPush, nil
	}
	pod := pods.Items[0]

	if len(pod.Status.InitContainerStatuses) > 0 {
		cs := pod.Status.InitContainerStatuses[0]
		clone = containerStageState(cs)
		if t := cs.State.Terminated; t != nil && t.ExitCode == 0 {
			clone.Commit = parseClonedCommit(t.Message)
		}
	}
	if len(pod.Status.ContainerStatuses) > 0 {
		buildAndPush = containerStageState(pod.Status.ContainerStatuses[0])
	}
	return clone, buildAndPush, nil
}

// containerStageState maps one container's k8s status into a StageState --
// State.Waiting means it hasn't started yet ("queued"), State.Running
// means it's in progress with a real start time, State.Terminated means
// it finished (success or failure) with both real timestamps.
func containerStageState(cs corev1.ContainerStatus) domain.StageState {
	switch {
	case cs.State.Terminated != nil:
		started := cs.State.Terminated.StartedAt.Time
		finished := cs.State.Terminated.FinishedAt.Time
		status := "success"
		if cs.State.Terminated.ExitCode != 0 {
			status = "failed"
		}
		return domain.StageState{Status: status, StartedAt: &started, FinishedAt: &finished}
	case cs.State.Running != nil:
		started := cs.State.Running.StartedAt.Time
		return domain.StageState{Status: "running", StartedAt: &started}
	default:
		return domain.StageState{Status: "queued"}
	}
}

// podFailureReason looks at the Job's pod for a more specific failure
// reason than the Job object alone carries. A container's own exit
// Reason (e.g. "Error") is rarely useful on its own -- live-confirmed a
// real push-permission failure surfaced as the uninformative "kaniko
// exited 1: Error" until this was fixed to pull the actual tail of the
// container's own log output, which carries Kaniko's real diagnostic
// message (e.g. "DENIED: requested access to the resource is denied").
// Best-effort throughout -- falls back to a generic message if the pod or
// its logs are already gone.
func (k *KanikoRunner) podFailureReason(ctx context.Context, jobName string) string {
	pods, err := k.clientset.CoreV1().Pods(buildNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if err != nil || len(pods.Items) == 0 {
		return "build failed"
	}
	pod := pods.Items[0]

	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			if tail := k.containerLogTail(ctx, pod.Name, cs.Name); tail != "" {
				return "git clone failed: " + tail
			}
			return fmt.Sprintf("git clone failed (%s exited %d)", cs.Name, cs.State.Terminated.ExitCode)
		}
	}

	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			if tail := k.containerLogTail(ctx, pod.Name, cs.Name); tail != "" {
				return tail
			}
			return fmt.Sprintf("kaniko exited %d: %s", cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
		}
		if cs.State.Waiting != nil {
			return cs.State.Waiting.Reason + ": " + cs.State.Waiting.Message
		}
	}
	return "build failed"
}

// containerLogTail returns a diagnostic-sized slice of one container's
// logs -- best-effort, empty string on any error (the caller falls back
// to a less specific message).
//
// Live-confirmed a real gap here: a 10-line tail is too small whenever
// the failing process itself prints a multi-hundred-line usage/flag
// dump on exit (e.g. Kaniko's cobra CLI rejecting an argument prints
// "Error: <reason>" followed by its full, alphabetized flag reference)
// -- a 10-line tail only ever captures the tail END of that flag
// reference, never the actual "Error:" line explaining what went wrong.
// Fetches a much larger window (300 lines) and, when the log looks like
// one of these dumps, extracts the real "Error:" line instead of
// returning the uninformative flag-reference tail.
func (k *KanikoRunner) containerLogTail(ctx context.Context, podName, containerName string) string {
	tailLines := int64(300)
	req := k.clientset.CoreV1().Pods(buildNamespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: containerName,
		TailLines: &tailLines,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		return ""
	}
	defer stream.Close()

	buf := make([]byte, 0, 32*1024)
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
	full := strings.TrimSpace(string(buf))
	if full == "" {
		return ""
	}

	for _, line := range strings.Split(full, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Error:") || strings.HasPrefix(trimmed, "error:") {
			return trimmed
		}
	}

	lines := strings.Split(full, "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (k *KanikoRunner) Logs(ctx context.Context, jobName string) (string, error) {
	pods, err := k.clientset.CoreV1().Pods(buildNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if err != nil {
		return "", fmt.Errorf("list pods for job %s: %w", jobName, err)
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pod found for job %s", jobName)
	}
	req := k.clientset.CoreV1().Pods(buildNamespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{})
	stream, err := req.Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("stream logs: %w", err)
	}
	defer stream.Close()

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
	return string(buf), nil
}

func gitCredsSecretName(jobName string) string {
	return "git-creds-" + jobName
}

// ensureGitCredsSecret creates the ephemeral per-build Secret holding a
// tenant's git token, referenced by the clone initContainer's GIT_TOKEN
// env var. Deleted by CleanupBuild once the build reaches a terminal
// status -- a tenant's credential should never outlive their build.
func (k *KanikoRunner) ensureGitCredsSecret(ctx context.Context, jobName, gitToken string) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitCredsSecretName(jobName),
			Namespace: buildNamespace,
		},
		StringData: map[string]string{"GIT_TOKEN": gitToken},
		Type:       corev1.SecretTypeOpaque,
	}
	if _, err := k.clientset.CoreV1().Secrets(buildNamespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create git-creds secret: %w", err)
	}
	return nil
}

// CleanupBuild removes the per-build git-creds Secret, if one was created
// for this build (private-repo clones only) -- a no-op, not an error, for
// public-repo builds that never created one.
func (k *KanikoRunner) CleanupBuild(ctx context.Context, jobName string) error {
	err := k.clientset.CoreV1().Secrets(buildNamespace).Delete(ctx, gitCredsSecretName(jobName), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete git-creds secret: %w", err)
	}
	return nil
}

func configGitSecretName(configID string) string {
	return "git-creds-config-" + configID
}

// EnsureConfigGitSecret provisions the persistent Secret backing a
// BuildConfig's private-repo credential -- distinct name prefix from
// gitCredsSecretName's ephemeral per-build ones (git-creds-build-<id> vs
// git-creds-config-<id>), so CleanupBuild's per-build delete can never
// collide with or accidentally remove a config's long-lived credential.
// Create-or-update: registering a config again (or rotating its token)
// overwrites in place.
func (k *KanikoRunner) EnsureConfigGitSecret(ctx context.Context, configID, gitToken string) (string, error) {
	name := configGitSecretName(configID)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: buildNamespace,
		},
		StringData: map[string]string{"GIT_TOKEN": gitToken},
		Type:       corev1.SecretTypeOpaque,
	}
	_, err := k.clientset.CoreV1().Secrets(buildNamespace).Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = k.clientset.CoreV1().Secrets(buildNamespace).Update(ctx, secret, metav1.UpdateOptions{})
	}
	if err != nil {
		return "", fmt.Errorf("provision config git-creds secret: %w", err)
	}
	return name, nil
}

// DeleteConfigGitSecret removes a BuildConfig's persistent credential --
// called when the config itself is deleted.
func (k *KanikoRunner) DeleteConfigGitSecret(ctx context.Context, configID string) error {
	err := k.clientset.CoreV1().Secrets(buildNamespace).Delete(ctx, configGitSecretName(configID), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete config git-creds secret: %w", err)
	}
	return nil
}
