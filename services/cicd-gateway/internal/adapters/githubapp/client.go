// Package githubapp is a minimal GitHub App client: app JWT, per-repository
// installation tokens, pull request files and commit statuses. Standard
// library only.
package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// maxPRFiles is the most files GitHub's pull request files API returns.
const maxPRFiles = 3000

type cachedToken struct {
	token   string
	expires time.Time
}

// Client authenticates as one GitHub App.
type Client struct {
	appID   string
	key     *rsa.PrivateKey
	baseURL string
	http    *http.Client
	now     func() time.Time

	mu       sync.Mutex
	installs map[string]int64      // repository -> installation id
	tokens   map[int64]cachedToken // installation id -> token
}

var _ ports.GitHost = (*Client)(nil)

// New parses the app's PEM private key (PKCS#1 or PKCS#8). baseURL is
// normally https://api.github.com.
func New(appID, privateKeyPEM, baseURL string) (*Client, error) {
	if strings.TrimSpace(appID) == "" {
		return nil, errors.New("github app id is empty")
	}
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return nil, errors.New("github app private key is not PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k8, err8 := x509.ParsePKCS8PrivateKey(block.Bytes); err8 == nil {
		rk, ok := k8.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github app private key is not RSA")
		}
		key = rk
	} else {
		return nil, fmt.Errorf("parse github app private key: %w", err)
	}
	return &Client{
		appID:    strings.TrimSpace(appID),
		key:      key,
		baseURL:  strings.TrimRight(baseURL, "/"),
		http:     &http.Client{Timeout: 15 * time.Second},
		now:      time.Now,
		installs: map[string]int64{},
		tokens:   map[int64]cachedToken{},
	}, nil
}

// appJWT is the short-lived RS256 token that authenticates as the app.
func (c *Client) appJWT() (string, error) {
	now := c.now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]interface{}{
		"iat": now.Add(-60 * time.Second).Unix(), // allow for clock drift
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": c.appID,
	})
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

func (c *Client) do(ctx context.Context, method, path, auth string, body, out interface{}) error {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("github %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// token returns an installation token for the app's installation on
// repository, cached until five minutes before it expires.
func (c *Client) token(ctx context.Context, repository string) (string, error) {
	c.mu.Lock()
	id, known := c.installs[repository]
	if known {
		if t, ok := c.tokens[id]; ok && c.now().Before(t.expires.Add(-5*time.Minute)) {
			c.mu.Unlock()
			return t.token, nil
		}
	}
	c.mu.Unlock()

	jwt, err := c.appJWT()
	if err != nil {
		return "", fmt.Errorf("sign github app jwt: %w", err)
	}
	if !known {
		var inst struct {
			ID int64 `json:"id"`
		}
		if err := c.do(ctx, http.MethodGet, "/repos/"+repository+"/installation", "Bearer "+jwt, nil, &inst); err != nil {
			return "", fmt.Errorf("find app installation for %s: %w", repository, err)
		}
		id = inst.ID
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := c.do(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", "Bearer "+jwt, nil, &tok); err != nil {
		return "", fmt.Errorf("installation token for %s: %w", repository, err)
	}
	c.mu.Lock()
	c.installs[repository] = id
	c.tokens[id] = cachedToken{token: tok.Token, expires: tok.ExpiresAt}
	c.mu.Unlock()
	return tok.Token, nil
}

// PullRequestFiles implements ports.GitHost.
func (c *Client) PullRequestFiles(ctx context.Context, repository string, number int) ([]string, bool, error) {
	tok, err := c.token(ctx, repository)
	if err != nil {
		return nil, false, err
	}
	var files []string
	for page := 1; page <= maxPRFiles/100; page++ {
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		path := fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100&page=%d", repository, number, page)
		if err := c.do(ctx, http.MethodGet, path, "token "+tok, nil, &batch); err != nil {
			return nil, false, err
		}
		for _, f := range batch {
			files = append(files, f.Filename)
			// A rename changes both paths.
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		if len(batch) < 100 {
			return files, true, nil
		}
	}
	return files, false, nil
}

// SetCommitStatus implements ports.GitHost.
func (c *Client) SetCommitStatus(ctx context.Context, repository, sha string, s ports.CommitStatus) error {
	tok, err := c.token(ctx, repository)
	if err != nil {
		return err
	}
	desc := s.Description
	if len(desc) > 140 { // GitHub's limit
		desc = desc[:137] + "..."
	}
	body := map[string]string{"state": s.State, "context": s.Context, "description": desc}
	if s.TargetURL != "" {
		body["target_url"] = s.TargetURL
	}
	return c.do(ctx, http.MethodPost, "/repos/"+repository+"/statuses/"+sha, "token "+tok, body, nil)
}

// maxFileBytes caps a file read through the contents API.
const maxFileBytes = 1 << 20

// DefaultBranchHead implements ports.GitHost.
func (c *Client) DefaultBranchHead(ctx context.Context, repository string) (string, string, error) {
	tok, err := c.token(ctx, repository)
	if err != nil {
		return "", "", err
	}
	get := func(u string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("Authorization", "token "+tok)
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("github GET %s: %d %s", u, resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := get("/repos/"+repository, &repo); err != nil {
		return "", "", err
	}
	var branch struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := get("/repos/"+repository+"/branches/"+url.PathEscape(repo.DefaultBranch), &branch); err != nil {
		return "", "", err
	}
	if repo.DefaultBranch == "" || branch.Commit.SHA == "" {
		return "", "", fmt.Errorf("github: no default branch head for %s", repository)
	}
	return repo.DefaultBranch, branch.Commit.SHA, nil
}

// GetFile implements ports.GitHost.
func (c *Client) GetFile(ctx context.Context, repository, path, ref string) ([]byte, bool, error) {
	tok, err := c.token(ctx, repository)
	if err != nil {
		return nil, false, err
	}
	u := "/repos/" + repository + "/contents/" + strings.TrimPrefix(path, "/") + "?ref=" + url.QueryEscape(ref)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+u, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "token "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("github GET %s: %d %s", u, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFileBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxFileBytes {
		return nil, false, fmt.Errorf("%s in %s is larger than %d bytes", path, repository, maxFileBytes)
	}
	return data, true, nil
}
