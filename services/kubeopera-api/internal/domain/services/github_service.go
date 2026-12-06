package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// installStateTTL is how long a user has between opening the GitHub
// install page and landing back on the callback.
const installStateTTL = 30 * time.Minute

// GitHubService connects tenants to the Tantilium GitHub App and reads
// their repositories through it. Every installation-scoped call first
// checks the installation is linked to the caller's tenant: GitHub would
// happily answer for any installation of the app.
type GitHubService struct {
	app      ports.GitHubApp
	repo     ports.GitHubInstallationRepository
	stateKey []byte
	now      func() time.Time
}

// NewGitHubService signs install states with stateKey, which must stay
// secret (main derives it from the app's private key).
func NewGitHubService(app ports.GitHubApp, repo ports.GitHubInstallationRepository, stateKey []byte) *GitHubService {
	return &GitHubService{app: app, repo: repo, stateKey: stateKey, now: time.Now}
}

// InstallURL returns the GitHub page where the user chooses an account and
// repositories, carrying a signed state naming their tenant and user.
func (s *GitHubService) InstallURL(tenantID, userID string) string {
	return s.app.InstallURL(s.signState(tenantID, userID, s.now().Add(installStateTTL)))
}

func (s *GitHubService) signState(tenantID, userID string, expires time.Time) string {
	payload := strings.Join([]string{tenantID, userID, strconv.FormatInt(expires.Unix(), 10)}, "|")
	mac := hmac.New(sha256.New, s.stateKey)
	mac.Write([]byte(payload))
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(payload)) + "." + enc.EncodeToString(mac.Sum(nil))
}

// checkState accepts a state only if it was signed here, has not expired,
// and names the same tenant and user that are now completing the install.
func (s *GitHubService) checkState(state, tenantID, userID string) bool {
	payloadB64, sigB64, ok := strings.Cut(state, ".")
	if !ok {
		return false
	}
	enc := base64.RawURLEncoding
	payload, err1 := enc.DecodeString(payloadB64)
	sig, err2 := enc.DecodeString(sigB64)
	if err1 != nil || err2 != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.stateKey)
	mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return false
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 || parts[0] != tenantID || parts[1] != userID {
		return false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	return err == nil && s.now().Unix() <= exp
}

// Connect completes an install: the state must be this user's, and the
// OAuth code must belong to a GitHub user who can access the installation.
// The installation ID alone proves nothing -- anyone can put any number
// in the callback URL.
func (s *GitHubService) Connect(ctx context.Context, tenantID, userID, email, code string, installationID int64, state string) (*models.GitHubInstallation, error) {
	if !s.checkState(state, tenantID, userID) {
		return nil, pkgerrors.NewValidationError("This GitHub connection link has expired or belongs to someone else. Start again from Tantilium.")
	}
	if code == "" || installationID <= 0 {
		return nil, pkgerrors.NewValidationError("GitHub did not send back the details needed to finish connecting.")
	}
	accounts, err := s.app.UserInstallations(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("verify installation with GitHub: %w", err)
	}
	for _, a := range accounts {
		if a.InstallationID != installationID {
			continue
		}
		inst := &models.GitHubInstallation{
			TenantID:         tenantID,
			InstallationID:   installationID,
			AccountLogin:     a.Login,
			AccountType:      a.Type,
			ConnectedBy:      userID,
			ConnectedByEmail: email,
			ConnectedAt:      s.now().UTC(),
		}
		if err := s.repo.Save(ctx, inst); err != nil {
			return nil, err
		}
		return inst, nil
	}
	return nil, pkgerrors.NewValidationError("Your GitHub account cannot access that installation.")
}

func (s *GitHubService) Installations(ctx context.Context, tenantID string) ([]*models.GitHubInstallation, error) {
	return s.repo.ListByTenant(ctx, tenantID)
}

// Disconnect unlinks the installation from the tenant. The app stays
// installed on GitHub; the account owner removes it there.
func (s *GitHubService) Disconnect(ctx context.Context, tenantID string, installationID int64) error {
	if err := s.owned(ctx, tenantID, installationID); err != nil {
		return err
	}
	return s.repo.Delete(ctx, tenantID, installationID)
}

func (s *GitHubService) owned(ctx context.Context, tenantID string, installationID int64) error {
	ok, err := s.repo.Exists(ctx, tenantID, installationID)
	if err != nil {
		return err
	}
	if !ok {
		return pkgerrors.NewNotFoundError("GitHub connection not found")
	}
	return nil
}

// notFound turns GitHub's 404 into the API's not-found error.
func notFound(err error, what string) error {
	if errors.Is(err, ports.ErrGitHubNotFound) {
		return pkgerrors.NewNotFoundError(what)
	}
	return err
}

// Repositories lists every repository shared with the tenant's
// installations. An installation GitHub no longer recognises (removed or
// suspended on GitHub) is reported in unavailable rather than failing the
// whole list.
func (s *GitHubService) Repositories(ctx context.Context, tenantID string) (repos []models.GitHubRepo, unavailable []int64, err error) {
	insts, err := s.repo.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	repos = []models.GitHubRepo{}
	for _, inst := range insts {
		list, err := s.app.Repositories(ctx, inst.InstallationID)
		if errors.Is(err, ports.ErrGitHubNotFound) {
			unavailable = append(unavailable, inst.InstallationID)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("list repositories of installation %d: %w", inst.InstallationID, err)
		}
		repos = append(repos, list...)
	}
	return repos, unavailable, nil
}

func (s *GitHubService) Branches(ctx context.Context, tenantID string, installationID int64, fullName string) ([]models.GitHubBranch, error) {
	if err := s.owned(ctx, tenantID, installationID); err != nil {
		return nil, err
	}
	branches, err := s.app.Branches(ctx, installationID, fullName)
	return branches, notFound(err, "Repository not found")
}

// RepoToken mints a clone token for a build, for a repository shared with
// one of the tenant's installations.
func (s *GitHubService) RepoToken(ctx context.Context, tenantID string, installationID int64, fullName string) (string, error) {
	if err := s.owned(ctx, tenantID, installationID); err != nil {
		return "", err
	}
	token, err := s.app.RepoToken(ctx, installationID, fullName)
	return token, notFound(err, "Repository not found")
}

// detectFiles are read (when present at the root) to work out how a
// repository runs.
var detectFiles = []string{"Dockerfile", "package.json", "go.mod", "requirements.txt", "pyproject.toml", "Gemfile"}

const maxDetectFileBytes = 256 << 10

func (s *GitHubService) Detect(ctx context.Context, tenantID string, installationID int64, fullName, ref string) (*models.RepoDetection, error) {
	if err := s.owned(ctx, tenantID, installationID); err != nil {
		return nil, err
	}
	root, err := s.app.RootFiles(ctx, installationID, fullName, ref)
	if err != nil {
		return nil, notFound(err, "Repository or branch not found")
	}
	present := map[string]bool{}
	for _, f := range root {
		present[f] = true
	}
	files := map[string][]byte{}
	for _, f := range detectFiles {
		if !present[f] {
			continue
		}
		b, err := s.app.FileContent(ctx, installationID, fullName, ref, f)
		if err != nil {
			return nil, notFound(err, "Repository or branch not found")
		}
		if len(b) > maxDetectFileBytes {
			b = b[:maxDetectFileBytes]
		}
		files[f] = b
	}
	return DetectRepo(fullName, ref, root, files), nil
}
