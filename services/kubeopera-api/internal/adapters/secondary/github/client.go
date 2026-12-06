// Package github talks to GitHub as the Tantilium GitHub App: app JWTs
// signed with its private key, installation tokens minted from those, and
// the one user-token exchange that proves who completed an install.
package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const (
	perPage = 100
	// Caps on paging, so one huge account can't stall a request.
	maxRepoPages   = 10
	maxBranchPages = 3
	maxFileBytes   = 1 << 20
)

type Config struct {
	AppID        string
	Slug         string
	PrivateKey   []byte // PEM
	ClientID     string
	ClientSecret string
	// APIURL and WebURL default to github.com; tests point them elsewhere.
	APIURL string
	WebURL string
}

type Client struct {
	cfg  Config
	key  *rsa.PrivateKey
	http *http.Client
	now  func() time.Time

	mu     sync.Mutex
	tokens map[int64]cachedToken // installation-wide tokens, for reads
}

type cachedToken struct {
	token   string
	expires time.Time
}

var _ ports.GitHubApp = (*Client)(nil)

func New(cfg Config) (*Client, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM(cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("parse GitHub App private key: %w", err)
	}
	if cfg.APIURL == "" {
		cfg.APIURL = "https://api.github.com"
	}
	if cfg.WebURL == "" {
		cfg.WebURL = "https://github.com"
	}
	cfg.APIURL = strings.TrimRight(cfg.APIURL, "/")
	cfg.WebURL = strings.TrimRight(cfg.WebURL, "/")
	return &Client{
		cfg:    cfg,
		key:    key,
		http:   &http.Client{Timeout: 20 * time.Second},
		now:    time.Now,
		tokens: map[int64]cachedToken{},
	}, nil
}

func (c *Client) InstallURL(state string) string {
	return fmt.Sprintf("%s/apps/%s/installations/new?state=%s", c.cfg.WebURL, url.PathEscape(c.cfg.Slug), url.QueryEscape(state))
}

// appJWT authenticates as the app itself (GitHub allows at most 10
// minutes; iat is backdated for clock drift).
func (c *Client) appJWT() (string, error) {
	now := c.now()
	return jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    c.cfg.AppID,
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}).SignedString(c.key)
}

// do sends a request and decodes a JSON response into out (unless nil).
// 404 maps to ports.ErrGitHubNotFound.
func (c *Client) do(ctx context.Context, method, rawURL, auth string, body, out interface{}) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ports.ErrGitHubNotFound
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GitHub %s %s: %d %s", method, req.URL.Path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 10<<20)).Decode(out)
}

type accessToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// mintToken asks GitHub for an installation token, optionally narrowed to
// repositories and permissions.
func (c *Client) mintToken(ctx context.Context, installationID int64, body interface{}) (accessToken, error) {
	appToken, err := c.appJWT()
	if err != nil {
		return accessToken{}, err
	}
	var tok accessToken
	err = c.do(ctx, http.MethodPost, fmt.Sprintf("%s/app/installations/%d/access_tokens", c.cfg.APIURL, installationID), "Bearer "+appToken, body, &tok)
	return tok, err
}

// installationToken returns a cached installation token with at least
// five minutes left, minting a new one otherwise.
func (c *Client) installationToken(ctx context.Context, installationID int64) (string, error) {
	c.mu.Lock()
	t, ok := c.tokens[installationID]
	c.mu.Unlock()
	if ok && c.now().Add(5*time.Minute).Before(t.expires) {
		return t.token, nil
	}
	tok, err := c.mintToken(ctx, installationID, nil)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.tokens[installationID] = cachedToken{token: tok.Token, expires: tok.ExpiresAt}
	c.mu.Unlock()
	return tok.Token, nil
}

func (c *Client) asInstallation(ctx context.Context, installationID int64, rawURL string, out interface{}) error {
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodGet, rawURL, "token "+token, nil, out)
}

func (c *Client) UserInstallations(ctx context.Context, code string) ([]models.GitHubAccount, error) {
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	form := url.Values{"client_id": {c.cfg.ClientID}, "client_secret": {c.cfg.ClientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.WebURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return nil, fmt.Errorf("decode GitHub token response: %w", err)
	}
	if tok.AccessToken == "" {
		// GitHub answers 200 with {"error":"bad_verification_code"} for a
		// used or expired code.
		return nil, fmt.Errorf("GitHub refused the authorization code: %s", tok.Error)
	}

	var accounts []models.GitHubAccount
	for page := 1; page <= maxRepoPages; page++ {
		var body struct {
			Installations []struct {
				ID      int64 `json:"id"`
				Account struct {
					Login string `json:"login"`
					Type  string `json:"type"`
				} `json:"account"`
			} `json:"installations"`
		}
		u := fmt.Sprintf("%s/user/installations?per_page=%d&page=%d", c.cfg.APIURL, perPage, page)
		if err := c.do(ctx, http.MethodGet, u, "Bearer "+tok.AccessToken, nil, &body); err != nil {
			return nil, err
		}
		for _, i := range body.Installations {
			accounts = append(accounts, models.GitHubAccount{InstallationID: i.ID, Login: i.Account.Login, Type: i.Account.Type})
		}
		if len(body.Installations) < perPage {
			break
		}
	}
	return accounts, nil
}

func (c *Client) Repositories(ctx context.Context, installationID int64) ([]models.GitHubRepo, error) {
	var repos []models.GitHubRepo
	for page := 1; page <= maxRepoPages; page++ {
		var body struct {
			Repositories []struct {
				FullName      string `json:"full_name"`
				Private       bool   `json:"private"`
				DefaultBranch string `json:"default_branch"`
			} `json:"repositories"`
		}
		u := fmt.Sprintf("%s/installation/repositories?per_page=%d&page=%d", c.cfg.APIURL, perPage, page)
		if err := c.asInstallation(ctx, installationID, u, &body); err != nil {
			return nil, err
		}
		for _, r := range body.Repositories {
			repos = append(repos, models.GitHubRepo{FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch, InstallationID: installationID})
		}
		if len(body.Repositories) < perPage {
			break
		}
	}
	return repos, nil
}

// githubName is the character set GitHub allows in account and
// repository names.
var githubName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// repoPath validates "owner/repo" so it can only ever name a repository
// (no extra path segments, no "." or "..").
func repoPath(fullName string) (string, error) {
	owner, name, ok := strings.Cut(fullName, "/")
	for _, part := range []string{owner, name} {
		if !ok || !githubName.MatchString(part) || part == "." || part == ".." {
			return "", fmt.Errorf("repository must be owner/name, got %q", fullName)
		}
	}
	return owner + "/" + name, nil
}

func (c *Client) Branches(ctx context.Context, installationID int64, fullName string) ([]models.GitHubBranch, error) {
	rp, err := repoPath(fullName)
	if err != nil {
		return nil, err
	}
	branches := []models.GitHubBranch{}
	for page := 1; page <= maxBranchPages; page++ {
		var body []models.GitHubBranch
		u := fmt.Sprintf("%s/repos/%s/branches?per_page=%d&page=%d", c.cfg.APIURL, rp, perPage, page)
		if err := c.asInstallation(ctx, installationID, u, &body); err != nil {
			return nil, err
		}
		branches = append(branches, body...)
		if len(body) < perPage {
			break
		}
	}
	return branches, nil
}

func (c *Client) RootFiles(ctx context.Context, installationID int64, fullName, ref string) ([]string, error) {
	rp, err := repoPath(fullName)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	u := fmt.Sprintf("%s/repos/%s/contents/?ref=%s", c.cfg.APIURL, rp, url.QueryEscape(ref))
	if err := c.asInstallation(ctx, installationID, u, &entries); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type == "file" {
			names = append(names, e.Name)
		}
	}
	return names, nil
}

func (c *Client) FileContent(ctx context.Context, installationID int64, fullName, ref, path string) ([]byte, error) {
	rp, err := repoPath(fullName)
	if err != nil {
		return nil, err
	}
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s", c.cfg.APIURL, rp, url.PathEscape(path), url.QueryEscape(ref))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "token "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ports.ErrGitHubNotFound
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub contents %s: %d", path, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxFileBytes))
}

// RepoToken mints a token that can only read this one repository's
// contents, so what a build holds can't reach the account's other repos.
func (c *Client) RepoToken(ctx context.Context, installationID int64, fullName string) (string, error) {
	if _, err := repoPath(fullName); err != nil {
		return "", err
	}
	_, name, _ := strings.Cut(fullName, "/")
	tok, err := c.mintToken(ctx, installationID, map[string]interface{}{
		"repositories": []string{name},
		"permissions":  map[string]string{"contents": "read"},
	})
	if err != nil {
		// GitHub answers 422 when the repository isn't shared with the
		// installation.
		if strings.Contains(err.Error(), ": 422 ") {
			return "", ports.ErrGitHubNotFound
		}
		return "", err
	}
	return tok.Token, nil
}
