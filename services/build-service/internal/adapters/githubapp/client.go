// Package githubapp is a minimal GitHub App client (standard library only):
// app JWT, per-repository installation tokens, and the contents API.
// Kept in step with cicd-gateway's adapter of the same name.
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

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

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
	installs map[string]int64
	tokens   map[int64]cachedToken
}

var _ ports.PlatformGit = (*Client)(nil)

// New parses the app's PEM private key (PKCS#1 or PKCS#8).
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
		appID: strings.TrimSpace(appID), key: key, baseURL: strings.TrimRight(baseURL, "/"),
		http: &http.Client{Timeout: 20 * time.Second}, now: time.Now,
		installs: map[string]int64{}, tokens: map[int64]cachedToken{},
	}, nil
}

func (c *Client) appJWT() (string, error) {
	now := c.now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]interface{}{
		"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": c.appID,
	})
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return fmt.Sprintf("github: %d %s", e.status, e.msg) }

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
		return &httpError{status: resp.StatusCode, msg: method + " " + path + ": " + strings.TrimSpace(string(msg))}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// tokenMinLife is the least time a token handed out has left. A run's
// clone token goes into a Secret that pods read when they start, perhaps
// many minutes later (Argo's queue, waiting for a node), and the refresher
// re-mints it only every 20 minutes. A token reused until just before it
// expired was handed to runs with minutes left, and their clone failed.
const tokenMinLife = 40 * time.Minute

// InstallationToken implements ports.PlatformGit. Tokens last an hour; one
// is reused only while it has tokenMinLife left.
func (c *Client) InstallationToken(ctx context.Context, repository string) (string, error) {
	c.mu.Lock()
	id, known := c.installs[repository]
	if known {
		if t, ok := c.tokens[id]; ok && c.now().Before(t.expires.Add(-tokenMinLife)) {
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

func contentsPath(repository, path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "/repos/" + repository + "/contents/" + strings.Join(parts, "/")
}

// GetFile implements ports.PlatformGit.
func (c *Client) GetFile(ctx context.Context, repository, path, branch string) (string, string, error) {
	tok, err := c.InstallationToken(ctx, repository)
	if err != nil {
		return "", "", err
	}
	var f struct {
		SHA      string `json:"sha"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := c.do(ctx, http.MethodGet, contentsPath(repository, path)+"?ref="+url.QueryEscape(branch), "token "+tok, nil, &f); err != nil {
		return "", "", err
	}
	if f.Encoding != "base64" {
		return "", "", fmt.Errorf("unexpected content encoding %q for %s", f.Encoding, path)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return "", "", fmt.Errorf("decode %s: %w", path, err)
	}
	return string(raw), f.SHA, nil
}

// PutFile implements ports.PlatformGit.
func (c *Client) PutFile(ctx context.Context, repository, path, branch, content, blobSHA, message string) (string, error) {
	tok, err := c.InstallationToken(ctx, repository)
	if err != nil {
		return "", err
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	err = c.do(ctx, http.MethodPut, contentsPath(repository, path), "token "+tok, map[string]string{
		"message": message, "content": base64.StdEncoding.EncodeToString([]byte(content)),
		"sha": blobSHA, "branch": branch,
	}, &out)
	var he *httpError
	if errors.As(err, &he) && (he.status == http.StatusConflict || he.status == http.StatusUnprocessableEntity) {
		return "", fmt.Errorf("%w: %v", ports.ErrGitConflict, err)
	}
	if err != nil {
		return "", err
	}
	return out.Commit.SHA, nil
}
