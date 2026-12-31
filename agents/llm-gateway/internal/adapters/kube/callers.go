// Package kube authenticates callers by their Kubernetes service account.
//
// A caller sends a projected service-account token minted for the gateway's
// audience. The gateway asks the API server whether the token is valid
// (TokenReview) and accepts only the service accounts it is configured with.
// No shared secret is involved. Accepted tokens are remembered for a minute
// so a busy caller does not cost a review per model call.
//
// Adapted from agent-registry/internal/adapters/kube.
package kube

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// ErrUnauthorized is returned for any token that is not an allowed caller.
var ErrUnauthorized = errors.New("not an allowed caller")

// Callers implements ports.Authenticator with TokenReview.
type Callers struct {
	apiURL   string
	client   *http.Client
	token    func() (string, error) // the gateway's own token, for the review call
	audience string
	allowed  map[string]bool // "namespace/serviceaccount"
	cacheFor time.Duration
	now      func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]accepted
}

type accepted struct {
	caller string
	at     time.Time
}

// Config sets up Callers.
type Config struct {
	Audience string
	// Allowed lists callers as namespace/serviceaccount.
	Allowed []string
}

// InCluster builds Callers from the pod's service account.
func InCluster(cfg Config) (*Callers, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a cluster")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("service account CA is not PEM")
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	token := func() (string, error) {
		b, err := os.ReadFile(saDir + "/token")
		return strings.TrimSpace(string(b)), err
	}
	return New("https://"+host+":"+port, client, token, cfg), nil
}

// New builds Callers against apiURL.
func New(apiURL string, client *http.Client, token func() (string, error), cfg Config) *Callers {
	allowed := map[string]bool{}
	for _, a := range cfg.Allowed {
		if a = strings.TrimSpace(a); a != "" {
			allowed[a] = true
		}
	}
	return &Callers{apiURL: strings.TrimRight(apiURL, "/"), client: client, token: token, audience: cfg.Audience, allowed: allowed,
		cacheFor: time.Minute, now: time.Now, cache: map[[32]byte]accepted{}}
}

type tokenReview struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Spec       struct {
		Token     string   `json:"token"`
		Audiences []string `json:"audiences,omitempty"`
	} `json:"spec"`
	Status struct {
		Authenticated bool     `json:"authenticated"`
		Audiences     []string `json:"audiences"`
		Error         string   `json:"error"`
		User          struct {
			Username string `json:"username"`
		} `json:"user"`
	} `json:"status"`
}

// Authenticate returns the caller's namespace/serviceaccount.
func (p *Callers) Authenticate(ctx context.Context, bearer string) (string, error) {
	if bearer == "" {
		return "", ErrUnauthorized
	}
	sum := sha256.Sum256([]byte(bearer))
	now := p.now()
	p.mu.Lock()
	if a, ok := p.cache[sum]; ok && now.Sub(a.at) < p.cacheFor {
		p.mu.Unlock()
		return a.caller, nil
	}
	p.mu.Unlock()
	caller, err := p.review(ctx, bearer)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	if len(p.cache) > 10000 {
		p.cache = map[[32]byte]accepted{}
	}
	p.cache[sum] = accepted{caller: caller, at: now}
	p.mu.Unlock()
	return caller, nil
}

func (p *Callers) review(ctx context.Context, bearer string) (string, error) {
	var review tokenReview
	review.APIVersion, review.Kind = "authentication.k8s.io/v1", "TokenReview"
	review.Spec.Token = bearer
	review.Spec.Audiences = []string{p.audience}
	body, _ := json.Marshal(review)
	own, err := p.token()
	if err != nil {
		return "", fmt.Errorf("read own token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiURL+"/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+own)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token review: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token review: HTTP %d", resp.StatusCode)
	}
	var out tokenReview
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("token review: %w", err)
	}
	if !out.Status.Authenticated || !contains(out.Status.Audiences, p.audience) {
		return "", ErrUnauthorized
	}
	rest, ok := strings.CutPrefix(out.Status.User.Username, "system:serviceaccount:")
	if !ok {
		return "", ErrUnauthorized
	}
	ns, sa, ok := strings.Cut(rest, ":")
	if !ok || !p.allowed[ns+"/"+sa] {
		return "", ErrUnauthorized
	}
	return ns + "/" + sa, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
