package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
)

// JobRunner launches and observes the one Kaniko Job per build, in the
// host cluster's dedicated kubeopera-builds namespace (never inside a
// tenant vCluster -- keeps build privileges and capacity centrally
// managed, per the original spec).
type JobRunner interface {
	// StartBuild creates the Kaniko Job for b and returns its Job name.
	// b.ImageRef must already be computed by the caller. gitToken is a
	// tenant-supplied credential for cloning a private repo -- deliberately
	// a separate parameter, never a field on domain.Build, matching
	// kubeopera-api's RegistryCredentials precedent (credentials must never
	// land in Postgres). Empty gitToken means a public/anonymous clone.
	StartBuild(ctx context.Context, b *domain.Build, gitToken string) (jobName string, err error)
	// JobStatus reports the current state of a previously-started Job.
	// Returns (status, errMsg). errMsg is only meaningful when status is
	// StatusFailed.
	JobStatus(ctx context.Context, jobName string) (status domain.BuildStatus, errMsg string, err error)
	// StageTimestamps reads the Job's pod for the real start/finish
	// boundaries of its "clone" and "build-and-push" phases -- used by the
	// background pipeline reporter (see BuildService.reportPipelineProgress)
	// to populate cicd-gateway's StageRun timeline with real timing rather
	// than just an overall pass/fail.
	StageTimestamps(ctx context.Context, jobName string) (clone, buildAndPush domain.StageState, err error)
	// Logs tails the Job's single pod's logs -- there is exactly one
	// container (kaniko) and one pod per Job (backoffLimit: 0).
	Logs(ctx context.Context, jobName string) (string, error)
	// CleanupBuild removes any per-build resources StartBuild created
	// beyond the Job itself (currently: the ephemeral git-credentials
	// Secret, if a private repo was cloned) -- called once a build reaches
	// a terminal status, so a tenant's git token never outlives its build.
	CleanupBuild(ctx context.Context, jobName string) error

	// EnsureConfigGitSecret provisions (or overwrites) a persistent Secret
	// for a BuildConfig, holding a git token that survives across every
	// future webhook-triggered rebuild -- distinct from the ephemeral
	// per-build secrets StartBuild/CleanupBuild manage, which are deleted
	// after one use. Returns the Secret's name for BuildConfig.GitSecretName.
	EnsureConfigGitSecret(ctx context.Context, configID, gitToken string) (secretName string, err error)
	// DeleteConfigGitSecret removes a BuildConfig's persistent git
	// credential -- called when the config itself is deleted.
	DeleteConfigGitSecret(ctx context.Context, configID string) error
}
