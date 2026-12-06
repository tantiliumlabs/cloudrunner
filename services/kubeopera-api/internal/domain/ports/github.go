package ports

import (
	"context"
	"errors"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// ErrGitHubNotFound means GitHub answered 404: the installation was
// removed or suspended, or the repository, branch or file is not visible
// to it.
var ErrGitHubNotFound = errors.New("not found on GitHub")

type GitHubInstallationRepository interface {
	// Save links an installation to a tenant; saving an existing link
	// refreshes its account details.
	Save(ctx context.Context, inst *models.GitHubInstallation) error
	ListByTenant(ctx context.Context, tenantID string) ([]*models.GitHubInstallation, error)
	Exists(ctx context.Context, tenantID string, installationID int64) (bool, error)
	Delete(ctx context.Context, tenantID string, installationID int64) error
}

// GitHubApp is the Tantilium GitHub App as seen from GitHub's API.
// Installation-scoped calls act as the app on that installation, so they
// only ever see repositories the account chose to share with it.
type GitHubApp interface {
	// InstallURL is where a user picks an account and repositories;
	// GitHub returns state unchanged to the callback.
	InstallURL(state string) string
	// UserInstallations exchanges the OAuth code from the install redirect
	// for the installations that user can administer. This is what proves
	// an installation ID belongs to the person claiming it.
	UserInstallations(ctx context.Context, code string) ([]models.GitHubAccount, error)
	Repositories(ctx context.Context, installationID int64) ([]models.GitHubRepo, error)
	Branches(ctx context.Context, installationID int64, fullName string) ([]models.GitHubBranch, error)
	// RootFiles lists the file names at the repository root on ref.
	RootFiles(ctx context.Context, installationID int64, fullName, ref string) ([]string, error)
	FileContent(ctx context.Context, installationID int64, fullName, ref, path string) ([]byte, error)
	// RepoToken mints a read-only token for one repository (valid about an
	// hour) for a build to clone with.
	RepoToken(ctx context.Context, installationID int64, fullName string) (string, error)
}
