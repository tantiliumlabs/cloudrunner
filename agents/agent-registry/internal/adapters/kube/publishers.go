// Package kube authenticates publishers by their Kubernetes service account.
//
// A publisher (agent-runtime) sends a projected service account token minted
// for the registry's audience. The registry asks the API server whether the
// token is valid (TokenReview) and accepts only the service accounts it is
// configured with. No shared secret is involved.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// ErrUnauthorized is returned for any token that is not an allowed publisher.
var ErrUnauthorized = errors.New("not an allowed publisher")

// Publishers implements ports.Publishers with TokenReview.
type Publishers struct {
	apiURL   string
	client   *http.Client
	token    func() (string, error) // the registry's own token, for the review call
	audience string
	allowed  map[string]bool // "namespace/serviceaccount"
}

// Config sets up Publishers.
type Config struct {
	Audience string
	// Allowed lists publishers as namespace/serviceaccount.
	Allowed []string
}

// InCluster builds Publishers from the pod's service account.
func InCluster(cfg Config) (*Publishers, error) {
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

// New builds Publishers against apiURL.
func New(apiURL string, client *http.Client, token func() (string, error), cfg Config) *Publishers {
	allowed := map[string]bool{}
	for _, a := range cfg.Allowed {
		if a = strings.TrimSpace(a); a != "" {
			allowed[a] = true
		}
	}
	return &Publishers{apiURL: strings.TrimRight(apiURL, "/"), client: client, token: token, audience: cfg.Audience, allowed: allowed}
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

// Authenticate returns the publisher's namespace/serviceaccount.
func (p *Publishers) Authenticate(ctx context.Context, bearer string) (string, error) {
	if bearer == "" {
		return "", ErrUnauthorized
	}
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
