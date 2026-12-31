package ports

import "context"

// Commit status states, as GitHub names them.
const (
	CommitStatePending = "pending"
	CommitStateSuccess = "success"
	CommitStateFailure = "failure"
	CommitStateError   = "error"
)

// CommitStatus is one status check on a commit.
type CommitStatus struct {
	State       string
	Context     string
	Description string
	TargetURL   string
}

// GitHost is the git provider API the platform's own pipelines use
// (the platform GitHub App). Repository is "owner/name".
type GitHost interface {
	// PullRequestFiles lists the files a pull request changes. complete is
	// false when the provider truncated the list.
	PullRequestFiles(ctx context.Context, repository string, number int) (files []string, complete bool, err error)
	SetCommitStatus(ctx context.Context, repository, sha string, status CommitStatus) error
	// GetFile reads path at ref. found is false when the file doesn't exist.
	GetFile(ctx context.Context, repository, path, ref string) (content []byte, found bool, err error)
	// DefaultBranchHead returns the repository's default branch and the
	// commit at its head.
	DefaultBranchHead(ctx context.Context, repository string) (branch, sha string, err error)
}
